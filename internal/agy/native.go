package agy

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/catalog"
	"github.com/ninehills/remote-acp/internal/store"
)

type Backend struct {
	db   *store.DB
	mu   sync.Mutex
	idle map[acp.SessionId]*idleSession
}

type idleSession struct {
	client *nativeSession
	timer  *time.Timer
}

func New(db *store.DB) *Backend {
	return &Backend{db: db, idle: make(map[acp.SessionId]*idleSession)}
}

func (b *Backend) Close() {
	b.mu.Lock()
	idle := b.idle
	b.idle = nil
	b.mu.Unlock()
	var wg sync.WaitGroup
	for _, slot := range idle {
		slot.timer.Stop()
		wg.Go(slot.client.close)
	}
	wg.Wait()
}

func (b *Backend) take(id acp.SessionId) *nativeSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	slot := b.idle[id]
	if slot == nil {
		return nil
	}
	delete(b.idle, id)
	slot.timer.Stop()
	return slot.client
}

func (b *Backend) keep(id acp.SessionId, n *nativeSession) {
	b.mu.Lock()
	defer b.mu.Unlock()
	slot := &idleSession{client: n}
	b.idle[id] = slot
	slot.timer = time.AfterFunc(10*time.Minute, func() {
		b.mu.Lock()
		if b.idle[id] != slot {
			b.mu.Unlock()
			return
		}
		delete(b.idle, id)
		b.mu.Unlock()
		n.close()
	})
}

// 只有在 session/prompt 之前失败才能用 PTY 重试，提交后的断线无法区分未收到与已执行。
func (b *Backend) resume(ctx context.Context, t *agent.Turn, prompt string) (bool, error) {
	n := b.take(t.ID)
	if n != nil && !n.matches(t) {
		n.close()
		n = nil
	}
	if n == nil {
		var err error
		n, err = startNative(t)
		if err != nil {
			return false, ctx.Err()
		}
	}
	ready, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := n.prepare(ready, b.db, t)
	cancel()
	if err != nil || ctx.Err() != nil {
		n.close()
		return false, ctx.Err()
	}
	blocks := []acp.ContentBlock{acp.TextBlock(prompt)}
	for _, image := range t.Images {
		data, err := os.ReadFile(image)
		if err != nil {
			n.close()
			return false, errors.New("读取临时图片失败")
		}
		blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(data), http.DetectContentType(data)))
	}
	if err = n.run(ctx, t, blocks); err != nil {
		n.close()
		return true, err
	}
	b.keep(t.ID, n)
	return true, nil
}

type nativeSession struct {
	id            acp.SessionId
	cwd           string
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	stdout        io.ReadCloser
	exited        chan struct{}
	conn          *acp.Connection
	active        atomic.Pointer[exchange]
	loaded        bool
	images        bool
	config        []acp.SessionConfigOption
	model         string
	explicitModel bool
}

func startNative(t *agent.Turn) (*nativeSession, error) {
	cmd := exec.Command("agy", "acp")
	cmd.Dir = t.Cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, writer, err := os.Pipe()
	if err != nil {
		_ = input.Close()
		return nil, err
	}
	cmd.Stdout = writer
	defer func() { _ = writer.Close() }()
	if err = cmd.Start(); err != nil {
		_ = output.Close()
		return nil, err
	}
	n := &nativeSession{id: acp.SessionId(t.Remote), cwd: t.Cwd, cmd: cmd, stdin: input, stdout: output, exited: make(chan struct{})}
	n.conn = acp.NewConnection(n.handle, input, output)
	n.conn.SetLogger(slog.New(slog.DiscardHandler))
	go func() {
		_ = cmd.Wait()
		close(n.exited)
	}()
	return n, nil
}

func (n *nativeSession) matches(t *agent.Turn) bool {
	select {
	case <-n.conn.Done():
		return false
	case <-n.exited:
		return false
	default:
		return n.id == acp.SessionId(t.Remote) && n.cwd == t.Cwd && (!n.explicitModel || t.Model != "")
	}
}

func (n *nativeSession) close() {
	defer func() { _ = n.stdout.Close() }()
	_ = n.stdin.Close()
	select {
	case <-n.exited:
	case <-time.After(1200 * time.Millisecond):
		_ = syscall.Kill(-n.cmd.Process.Pid, syscall.SIGKILL)
		<-n.exited
	}
}

func (n *nativeSession) prepare(ctx context.Context, db *store.DB, t *agent.Turn) error {
	if !n.loaded {
		info, err := acp.SendRequest[acp.InitializeResponse](n.conn, ctx, acp.AgentMethodInitialize, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
		if err != nil {
			return err
		}
		if info.ProtocolVersion != acp.ProtocolVersionNumber || !info.AgentCapabilities.LoadSession {
			return errors.New("agy acp 不支持加载 ACP v1 会话")
		}
		n.images = info.AgentCapabilities.PromptCapabilities.Image
		res, err := acp.SendRequest[acp.LoadSessionResponse](n.conn, ctx, acp.AgentMethodSessionLoad, acp.LoadSessionRequest{Cwd: n.cwd, SessionId: n.id, McpServers: []acp.McpServer{}})
		if err != nil {
			return err
		}
		n.config = res.ConfigOptions
		n.loaded = true
	}
	if len(t.Images) > 0 && !n.images {
		return errors.New("agy acp 不支持图片")
	}
	if t.Model == "" {
		n.model = n.current("model")
		return nil
	}
	models, err := db.Models(ctx, false)
	if err != nil {
		return err
	}
	model, effort, ok := catalog.Lookup(models, t.Model)
	if !ok {
		return errors.New("未找到指定的 AGY 模型")
	}
	if effort == "" {
		effort = t.Effort
	}
	if err := n.set(ctx, "model", model.ID); err != nil {
		return err
	}
	if effort != "" {
		if err := n.set(ctx, "thought_level", effort); err != nil {
			return err
		}
	}
	if n.current("model") != model.ID || effort != "" && n.current("thought_level") != effort {
		return errors.New("AGY 未确认所选模型和思考等级")
	}
	n.model = t.Model
	n.explicitModel = true
	return nil
}

func (n *nativeSession) current(key acp.SessionConfigId) string {
	for _, o := range n.config {
		if o.Select != nil && o.Select.Id == key {
			return string(o.Select.CurrentValue)
		}
	}
	return ""
}

func (n *nativeSession) set(ctx context.Context, key acp.SessionConfigId, value string) error {
	if n.current(key) == value {
		return nil
	}
	res, err := acp.SendRequest[acp.SetSessionConfigOptionResponse](n.conn, ctx, acp.AgentMethodSessionSetConfigOption, acp.SetSessionConfigOptionRequest{
		ValueId: &acp.SetSessionConfigOptionValueId{SessionId: n.id, ConfigId: key, Value: acp.SessionConfigValueId(value)},
	})
	if err == nil {
		n.config = res.ConfigOptions
	}
	return err
}

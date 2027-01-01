package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/catalog"
	"github.com/ninehills/remote-acp/internal/process"
)

type item struct {
	ID, Type, Text, Command, Status, Server, Tool, Query, Progress string
	Output                                                         string `json:"aggregated_output"`
	ExitCode                                                       *int   `json:"exit_code"`
}

type event struct {
	Type    string
	Thread  string `json:"thread_id"`
	Item    item
	Message string
	Error   json.RawMessage
}

var errBusy = errors.New("云端线程仍在处理上一回合，请稍后续聊")

func Run(ctx context.Context, t *agent.Turn, prompt string) error {
	if t.Remote != "" && time.Since(t.LastReply) >= 30*time.Minute {
		prepareResume(ctx, t)
	}
	if t.Remote == "" && t.Target == "" && t.Choice != "" {
		id, err := catalog.ResolveCodex(ctx, t.Choice)
		if err != nil {
			return err
		}
		if err = t.Resolve(ctx, id); err != nil {
			return err
		}
	}
	deadline := time.Now().Add(90 * time.Second)
	for delay := time.Second; ; delay = min(8*time.Second, 2*delay) {
		err := execute(ctx, t, prompt)
		if !errors.Is(err, errBusy) || time.Now().Add(delay).After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
}

func arguments(t *agent.Turn) []string {
	args := []string{"exec", "--cloud", "--json", "--skip-git-repo-check"}
	if t.Effort != "" {
		args = append(args, "--effort", t.Effort)
	}
	if t.Remote != "" {
		args = append(args, "resume", t.Remote)
	} else {
		if t.Model != "" {
			args = append(args, "--model", t.Model)
		}
		if t.Target != "" {
			args = append(args, "--env", t.Target)
		}
	}
	for _, file := range t.Images {
		args = append(args, "--image", file)
	}
	// 首轮 --image 接受多个路径，需将读取 stdin 的 "-" 与最后一个路径分隔。
	if len(t.Images) > 0 {
		args = append(args, "--")
	}
	return append(args, "-")
}

func execute(ctx context.Context, t *agent.Turn, prompt string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command("codex", arguments(t)...)
	cmd.Dir = t.Cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.WaitDelay = 2 * time.Second
	var stderr diagnostic
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer process.Watch(ctx, cmd)()
	stream := stream{turn: t, seen: map[string]string{}, tools: map[string]bool{}}
	received, err := stream.read(ctx, out)
	if err != nil {
		stop()
		_ = out.Close()
	}
	exit := cmd.Wait()
	if err != nil {
		return err
	}
	// 仅在 CLI 明确拒绝新回合且没有任何事件时重试，避免重复执行已经受理的提示词。
	if exit != nil && !received && t.Remote != "" && strings.TrimSpace(stderr.b.String()) == "Error: remote thread already has an active turn" {
		return errBusy
	}
	if exit != nil || !stream.completed || stream.failed {
		return stream.failure(exit, stderr.b.String())
	}
	if t.Remote == "" {
		return errors.New("云端未返回 thread_id")
	}
	return nil
}

type stream struct {
	turn                       *agent.Turn
	seen                       map[string]string
	tools                      map[string]bool
	started, completed, failed bool
	problem                    diagnostic
	lastMessage                string
}

func (s *stream) read(ctx context.Context, out io.Reader) (bool, error) {
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 16<<20)
	received := false
	for sc.Scan() {
		received = true
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Type == "" {
			return received, errors.New("codex 返回了无效的 JSONL")
		}
		if err := s.handle(ctx, e); err != nil {
			return received, err
		}
	}
	return received, sc.Err()
}

func (s *stream) handle(ctx context.Context, e event) error {
	switch e.Type {
	case "thread.started":
		return s.turn.Bind(e.Thread)
	case "turn.started":
		s.started = true
	case "turn.completed":
		s.completed = true
	case "turn.failed", "error":
		s.failed = true
		s.problem.addEvent(e)
	case "item.started", "item.updated", "item.completed":
		i := e.Item
		switch i.Type {
		case "agent_message", "reasoning":
			key := i.Type + "." + i.ID
			prior := s.seen[key]
			if !strings.HasPrefix(i.Text, prior) || i.Text == prior {
				return nil
			}
			delta := i.Text[len(prior):]
			s.seen[key] = i.Text
			if i.Type == "reasoning" {
				return s.turn.Emit(ctx, acp.UpdateAgentThoughtText(delta))
			}
			if s.lastMessage != "" && s.lastMessage != key {
				delta = "\n\n" + delta
			}
			s.lastMessage = key
			return s.turn.Emit(ctx, acp.UpdateAgentMessageText(delta))
		case "command_execution", "mcp_tool_call", "web_search", "file_change", "collab_tool_call", "dynamic_tool_call", "tool_call":
			return s.tool(ctx, i, e.Type == "item.completed")
		}
	}
	return nil
}

func (s *stream) tool(ctx context.Context, i item, done bool) error {
	id := acp.ToolCallId(fmt.Sprintf("codex-%d-%s", s.turn.Number, i.ID))
	status := acp.ToolCallStatusInProgress
	if done {
		status = acp.ToolCallStatusCompleted
	}
	if i.Status == "failed" || i.Status == "declined" || i.Status == "interrupted" || i.ExitCode != nil && *i.ExitCode != 0 {
		status = acp.ToolCallStatusFailed
	}
	var content []acp.ToolCallContent
	if i.Progress != "" {
		content = []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(i.Progress))}
	}
	if i.Output != "" {
		content = []acp.ToolCallContent{acp.ToolContent(acp.TextBlock(i.Output))}
	}
	if s.tools[i.ID] {
		return s.turn.Emit(ctx, acp.UpdateToolCall(id, acp.WithUpdateStatus(status), acp.WithUpdateContent(content)))
	}
	s.tools[i.ID] = true
	title, kind := i.Type, acp.ToolKindOther
	switch i.Type {
	case "command_execution":
		title, kind = i.Command, acp.ToolKindExecute
	case "web_search":
		title, kind = i.Query, acp.ToolKindSearch
	case "file_change":
		title, kind = "云端文件变更", acp.ToolKindEdit
	case "mcp_tool_call", "dynamic_tool_call", "tool_call":
		title = strings.TrimPrefix(i.Server+"."+i.Tool, ".")
	}
	if title == "" {
		title = i.Type
	}
	return s.turn.Emit(ctx, acp.StartToolCall(id, title, acp.WithStartKind(kind), acp.WithStartStatus(status), acp.WithStartContent(content)))
}

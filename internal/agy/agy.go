package agy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/buildkite/osc7501"
	"github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/terminal"
)

type dialogue struct {
	turn                         *agent.Turn
	p                            *terminal.Console
	meta                         metadata
	state                        osc7501.Report
	stream                       textStream
	sent, working, help, checked bool
	pending, answered            menu
	attachments                  int
	attachedAt                   time.Time
	questions                    int
	changed                      time.Time
}

var errTrustOnce = errors.New("仅本轮信任目录")

func (b *Backend) Run(ctx context.Context, t *agent.Turn, prompt string) error {
	if t.Choice != "" && t.Target == "" {
		t.Target = t.Choice
	}
	if !validPrompt(prompt) {
		return acp.NewInvalidParams("提示词中含有终端控制字符")
	}
	verified, once, err := b.db.AGYBinding(ctx, t.Session)
	if err != nil {
		return err
	}
	if once {
		if err := confirmDirectory(ctx, t); err != nil {
			return err
		}
	}
	if verified {
		if handled, err := b.resume(ctx, t, prompt); handled || err != nil {
			return err
		}
	}
	err = b.runPTY(ctx, t, prompt, once)
	if !once && errors.Is(err, errTrustOnce) && ctx.Err() == nil {
		return b.runPTY(ctx, t, prompt, true)
	}
	return err
}

func (b *Backend) runPTY(ctx context.Context, t *agent.Turn, prompt string, trustOnce bool) error {
	dir, err := os.MkdirTemp("", "remote-acp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	pipe, command, err := newStatus(dir)
	if err != nil {
		return err
	}
	defer func() { _ = pipe.Close() }()
	p, err := start(t, pipe.Name(), command, trustOnce)
	if err != nil {
		return err
	}
	d := dialogue{turn: t, p: p, changed: time.Now()}
	if trustOnce {
		d.questions = 1
	}
	err = d.loop(ctx, prompt, pipe)
	if err != nil && d.sent {
		_ = p.Keys("\x1b")
	}
	exit := p.Close()
	if exit == nil && d.working && (err == nil || errors.Is(err, context.Canceled)) {
		frame := p.Screen(false)
		if failure := d.stream.failure(frame); failure != nil {
			return failure
		}
		// 新建会话的状态行可能先给出本机 ID，退出提示才给出 --remote-agent 可用的 ID。
		if id := resumeID(frame); id != "" {
			if bindErr := t.Bind(id); bindErr != nil {
				return bindErr
			}
			if bindErr := b.db.ConfirmAGY(t.Session, trustOnce); bindErr != nil {
				return bindErr
			}
		}
	}
	if err != nil {
		return err
	}
	if exit != nil {
		return errors.New("agy 未正常退出")
	}
	if t.Remote == "" {
		return errors.New("agy 未返回远端续聊 ID")
	}
	if d.meta.Conversation != "" {
		return d.meta.usage(ctx, t)
	}
	return nil
}

func resumeID(screen string) string {
	lines := strings.Split(strings.TrimSpace(screen), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if len(lines) < 2 || !strings.HasPrefix(strings.TrimSpace(lines[len(lines)-2]), "Resume with --remote-agent") || !strings.HasPrefix(last, "agy --remote-agent --conversation") {
		return ""
	}
	id := strings.TrimLeft(strings.TrimPrefix(last, "agy --remote-agent --conversation"), " =")
	if uuid.Validate(id) != nil {
		return ""
	}
	return id
}

const frameInterval = 150 * time.Millisecond

func (d *dialogue) loop(ctx context.Context, prompt string, pipe *os.File) error {
	tick := time.NewTicker(frameInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d.p.EOF:
			return errors.New("agy 在回合完成前退出，请检查登录、项目及远端会话")
		case r := <-d.p.Reports:
			if r.State == osc7501.StateError {
				return errors.New("远端回合出错，请在 agy agentview --remote-agent 中查看")
			}
			d.observe(r)
		case <-tick.C:
			if err := d.meta.read(pipe); err != nil {
				return err
			}
			done, err := d.advance(ctx, prompt)
			if err != nil || done {
				return err
			}
		}
	}
}

func (d *dialogue) observe(r osc7501.Report) {
	// 启动和恢复会话时也可能收到上一轮的完成通知。
	if r.State == osc7501.StateDone && !d.working {
		return
	}
	if r.State == osc7501.StateWorking && d.sent {
		d.working = true
	}
	if d.state == r {
		return
	}
	d.changed = time.Now()
	d.pending = menu{}
	d.answered = menu{}
	d.state = r
}

func (d *dialogue) advance(ctx context.Context, prompt string) (bool, error) {
	elapsed := time.Since(d.changed)
	switch {
	case elapsed < frameInterval:
		return false, nil
	case d.state.State == osc7501.StateBlocked:
		return false, d.blocked(ctx)
	case !d.sent:
		return false, d.prepare(ctx, prompt)
	case !d.working:
		if elapsed > 45*time.Second {
			return false, errors.New("agy 未确认开始处理提示词")
		}
		return false, nil
	}
	final := d.state.State == osc7501.StateDone
	frame := d.p.Screen(true)
	if err := d.stream.failure(frame); err != nil {
		return false, err
	}
	if text := d.stream.delta(frame, d.state.Msg, final); text != "" {
		if err := d.turn.Emit(ctx, acp.UpdateAgentMessageText(text)); err != nil {
			return false, err
		}
	}
	if final && d.stream.sent == "" {
		return false, errors.New("AGY 已结束回合，但未读取到回复，请在 agy agentview --remote-agent 中查看")
	}
	if d.state.State == osc7501.StateIdle && elapsed > 5*time.Second {
		return false, errors.New("agy 未发送完成状态")
	}
	return final, nil
}

func (d *dialogue) prepare(ctx context.Context, prompt string) error {
	if time.Since(d.changed) > 90*time.Second {
		return errors.New("等待 agy 远端会话超时，请检查登录及项目")
	}
	screen := d.p.Screen(false)
	if strings.Contains(screen, "⚠ Project Not Found") {
		return errors.New("agy 未找到指定远端项目，已阻止回退到默认项目")
	}
	if strings.Contains(screen, "⚠ Conversation Not Found") || strings.Contains(screen, "is a local conversation") {
		return errors.New("agy 未找到指定远端会话")
	}
	if !d.attachedAt.IsZero() && time.Since(d.attachedAt) > 12*time.Second {
		return errors.New("AGY 未确认图片附件，已停止发送")
	}
	if d.state.State != osc7501.StateIdle || strings.Contains(screen, "Loading conversation") {
		return nil
	}
	if d.turn.Remote != "" && d.meta.Conversation != d.turn.Remote {
		return nil
	}
	if d.help {
		name, id := project(screen)
		if id == "" {
			return nil
		}
		if !strings.EqualFold(name, d.turn.Target) && id != d.turn.Target {
			return errors.New("agy 当前远端项目与 --project 不符")
		}
		if err := d.turn.Resolve(ctx, id); err != nil {
			return err
		}
		d.checked = true
		d.help = false
		return d.p.Keys("\x1b")
	}
	head, ready := body(screen)
	if !ready {
		return nil
	}
	// 启动时状态行会先报告 CLI 的默认模型，等待本次选择生效后再发出提示词。
	if d.turn.Model != "" && d.meta.Model.ID != d.turn.Model {
		if time.Since(d.changed) > 15*time.Second {
			return errors.New("AGY 未确认所选模型，已停止发送。请用 /model --refresh 刷新列表")
		}
		return nil
	}
	if d.turn.Target != "" && !d.checked {
		d.help = true
		if err := d.p.Keys("/help"); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		return d.p.Keys("\r")
	}
	if d.attachments > 0 {
		banner := fmt.Sprintf("📎 %d media attached", d.attachments)
		if !strings.Contains(head[strings.LastIndexByte(head, '\n')+1:], banner) {
			return nil
		}
	}
	if d.attachments < len(d.turn.Images) {
		file := d.turn.Images[d.attachments]
		d.attachments++
		d.attachedAt = time.Now()
		return d.p.Keys("\x1b[200~" + file + "\x1b[201~")
	}
	d.stream.base, _ = body(d.p.Screen(true))
	d.sent = true
	d.changed = time.Now()
	return paste(ctx, d.p, prompt)
}

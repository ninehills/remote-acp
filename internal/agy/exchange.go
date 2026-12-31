package agy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/agent"
)

type exchange struct {
	ctx      context.Context
	stop     context.CancelCauseFunc
	turn     *agent.Turn
	model    string
	question *chatQuestion
}

func (n *nativeSession) run(ctx context.Context, t *agent.Turn, blocks []acp.ContentBlock) error {
	for seq := 1; ; seq++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		e := &exchange{turn: t, model: n.model}
		e.ctx, e.stop = context.WithCancelCause(ctx)
		n.active.Store(e)
		result, err := n.prompt(e.ctx, blocks)
		n.active.Store(nil)
		e.stop(nil)
		if err != nil {
			return err
		}
		if result.StopReason == acp.StopReasonCancelled {
			return context.Canceled
		}
		if result.StopReason == "" {
			return errors.New("agy acp 缺少回合结束状态")
		}
		if e.question == nil || result.StopReason != acp.StopReasonEndTurn {
			t.Response = result
			if e.question != nil {
				return t.Emit(ctx, e.question.original)
			}
			return nil
		}
		answer, err := e.question.ask(ctx, t, seq)
		if err != nil {
			return err
		}
		blocks = []acp.ContentBlock{acp.TextBlock(answer)}
	}
}

func (n *nativeSession) prompt(ctx context.Context, blocks []acp.ContentBlock) (acp.PromptResponse, error) {
	type outcome struct {
		result acp.PromptResponse
		err    error
	}
	done := make(chan outcome, 1)
	rpc, stop := context.WithCancel(context.Background())
	defer stop()
	go func() {
		r, err := acp.SendRequest[acp.PromptResponse](n.conn, rpc, acp.AgentMethodSessionPrompt, acp.PromptRequest{SessionId: n.id, Prompt: blocks})
		done <- outcome{r, err}
	}()
	select {
	case out := <-done:
		if ctx.Err() != nil {
			return acp.PromptResponse{}, context.Cause(ctx)
		}
		if out.err != nil {
			return acp.PromptResponse{}, errors.New("AGY 原生回合中断，未自动重发。请在 agy agentview --remote-agent 中确认进度")
		}
		return out.result, nil
	case <-ctx.Done():
		// 让官方 CLI 有机会将取消传到云端，再回收本机进程。
		go func() {
			_ = n.conn.SendNotification(rpc, acp.AgentMethodSessionCancel, acp.CancelNotification{SessionId: n.id})
		}()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
		}
		return acp.PromptResponse{}, context.Cause(ctx)
	}
}

func (n *nativeSession) handle(ctx context.Context, method string, raw json.RawMessage) (any, *acp.RequestError) {
	e := n.active.Load()
	switch method {
	case acp.ClientMethodSessionUpdate:
		// session/load 会重复发回历史，回放由外层 SQLite 负责。
		if e == nil || e.ctx.Err() != nil {
			return nil, nil
		}
		var p acp.SessionNotification
		if err := json.Unmarshal(raw, &p); err != nil {
			e.stop(errors.New("无法解析 agy acp 回合事件"))
			return nil, nil
		}
		if p.SessionId == n.id {
			if err := e.update(p.Update); err != nil {
				e.stop(err)
			}
		}
		return nil, nil
	case acp.ClientMethodSessionRequestPermission:
		var p acp.RequestPermissionRequest
		if e == nil || json.Unmarshal(raw, &p) != nil || p.SessionId != n.id {
			return nil, acp.NewInvalidParams("无效的 AGY 审批请求")
		}
		prompt, cancel := context.WithCancel(e.ctx)
		defer cancel()
		unlink := context.AfterFunc(ctx, cancel)
		defer unlink()
		res, err := e.turn.RequestPermission(prompt, p)
		if err != nil {
			e.stop(err)
			return nil, acp.NewInvalidParams("AGY 审批请求未完成")
		}
		return res, nil
	default:
		return nil, acp.NewMethodNotFound(method)
	}
}

func (e *exchange) update(u acp.SessionUpdate) error {
	switch {
	case u.AgentMessageChunk != nil:
		a := u.AgentMessageChunk
		if err := a.Meta.Set("remote-acp/agy", map[string]string{"transport": "acp"}); err != nil {
			return err
		}
		if e.question != nil {
			if err := e.turn.Emit(e.ctx, e.question.original); err != nil {
				return err
			}
			e.question = nil
		}
		if a.MessageId == nil && a.Content.Text != nil {
			if q := questionFromChat(a.Content.Text.Text); q != nil {
				q.original = u
				e.question = q
				return nil
			}
		}
	case u.UsageUpdate != nil:
		if err := u.UsageUpdate.Meta.Set("remote-acp/agy", map[string]string{"transport": "acp", "model": e.model}); err != nil {
			return err
		}
	case u.AgentThoughtChunk != nil || u.ToolCall != nil || u.ToolCallUpdate != nil || u.Plan != nil:
	default:
		return nil
	}
	return e.turn.Emit(e.ctx, u)
}

type chatQuestion struct {
	title    string
	options  []acp.PermissionOption
	original acp.SessionUpdate
}

// AGY 1.6.7 远端表单接受选择后仍可能停在待回答状态。使用官方聊天作答路径，
// 只识别 CLI 独立发送的无 messageId 选择题，保留模型生成的 Markdown。
func questionFromChat(text string) *chatQuestion {
	if len(text) < 2 || !strings.HasPrefix(text, "\n") || !strings.HasSuffix(text, "\n") {
		return nil
	}
	lines := strings.Split(text[1:len(text)-1], "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) == "" {
		return nil
	}
	q := &chatQuestion{title: lines[0]}
	for i, line := range lines[1:] {
		key := strconv.Itoa(i + 1)
		name, ok := strings.CutPrefix(line, "- ["+key+"] ")
		if !ok || strings.TrimSpace(name) == "" {
			return nil
		}
		q.options = append(q.options, acp.PermissionOption{OptionId: acp.PermissionOptionId(key), Name: name, Kind: acp.PermissionOptionKindAllowOnce})
	}
	q.options = append(q.options, acp.PermissionOption{OptionId: "skip", Name: "跳过", Kind: acp.PermissionOptionKindRejectOnce})
	return q
}

func (q *chatQuestion) ask(ctx context.Context, t *agent.Turn, seq int) (string, error) {
	id := acp.ToolCallId(fmt.Sprintf("agy-%d-question-%d", t.Number, seq))
	key, err := t.Ask(ctx, q.title, q.options, id)
	if err != nil {
		return "", err
	}
	for _, o := range q.options {
		if o.OptionId == key {
			if err := t.RecordAnswer(q.title, o.Name); err != nil {
				return "", err
			}
			if key == "skip" {
				return "跳过此问题", nil
			}
			return string(key), nil
		}
	}
	return "", errors.New("无效的 AGY 选项")
}

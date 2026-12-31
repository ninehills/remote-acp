package agent

import (
	"context"
	"errors"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/catalog"
	"github.com/ninehills/remote-acp/internal/store"
)

type Turn struct {
	store.Session
	Images   []string
	Number   int64
	Response acp.PromptResponse
	server   *server
	markdown agyMarkdown
}

func (t *Turn) Resolve(ctx context.Context, id string) error {
	if t.Choice == "" || t.Target == id {
		return nil
	}
	if !catalog.ValidName(id) {
		return errors.New("无效的云端目标 ID")
	}
	if err := t.server.db.Resolve(ctx, t.Session, id); err != nil {
		return err
	}
	t.Target = id
	return nil
}

func (t *Turn) Bind(remote string) error {
	if !catalog.ValidName(remote) {
		return errors.New("无效的云端会话 ID")
	}
	if remote == t.Remote {
		return nil
	}
	if err := t.server.db.Bind(t.Session, remote); err != nil {
		return err
	}
	t.Remote = remote
	return nil
}

func (t *Turn) Emit(ctx context.Context, u acp.SessionUpdate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := t.server.db.Append(t.ID, t.Number, u); err != nil {
		return err
	}
	return t.server.send(ctx, t.ID, u, &t.markdown)
}

func (t *Turn) RecordAnswer(title, answer string) error {
	t.markdown = agyMarkdown{}
	return t.server.db.Append(t.ID, t.Number, acp.UpdateAgentMessageText(title), acp.UpdateUserMessageText(answer))
}

func (t *Turn) Ask(ctx context.Context, title string, opts []acp.PermissionOption, id acp.ToolCallId) (acp.PermissionOptionId, error) {
	res, err := t.RequestPermission(ctx, acp.RequestPermissionRequest{
		Options: opts, ToolCall: acp.ToolCallUpdate{ToolCallId: id, Title: acp.PatchSet(title), Status: acp.PatchSet(acp.ToolCallStatusPending)},
	})
	if err != nil {
		return "", err
	}
	if res.Outcome.Selected == nil {
		return "", context.Canceled
	}
	return res.Outcome.Selected.OptionId, nil
}

func (t *Turn) RequestPermission(ctx context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	p.SessionId = t.ID
	res, err := t.server.conn.RequestPermission(ctx, p)
	if err != nil || res.Outcome.Cancelled != nil {
		return res, err
	}
	if res.Outcome.Selected == nil {
		return acp.RequestPermissionResponse{}, errors.New("客户端返回了无效审批结果")
	}
	for _, o := range p.Options {
		if o.OptionId == res.Outcome.Selected.OptionId {
			return res, nil
		}
	}
	return acp.RequestPermissionResponse{}, errors.New("客户端返回了未知审批选项")
}

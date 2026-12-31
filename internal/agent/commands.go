package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/catalog"
)

func (s *server) heading(name string) string {
	_, label := s.kind()
	if name == "" {
		name = "默认"
	}
	return fmt.Sprintf("**%s** · %s", label, inline(name))
}

func (t *Turn) announceTarget(ctx context.Context) error {
	if t.Remote != "" {
		return nil
	}
	if t.Choice == "" {
		targets, err := t.server.db.Targets(ctx)
		if err != nil || len(targets) == 0 {
			return err
		}
	}
	return t.Emit(ctx, acp.UpdateAgentMessageText(t.server.heading(t.Choice)+"\n\n"))
}

func (s *server) availableCommands() []acp.AvailableCommand {
	command := func(name, label string) acp.AvailableCommand {
		input := acp.UnstructuredCommandInput{Hint: "名称、ID、default 或 --refresh"}
		return acp.AvailableCommand{
			Name: name, Description: "查看或选择" + label,
			Input: &acp.AvailableCommandInput{Unstructured: &input},
		}
	}
	list := []acp.AvailableCommand{command("model", "模型"), command("effort", "思考等级")}
	if s.dynamic() {
		id, label := s.kind()
		list = append(list, command(string(id), label))
	}
	return list
}

func (s *server) control(blocks []acp.ContentBlock) (string, string, bool) {
	if len(blocks) != 1 || blocks[0].Text == nil {
		return "", "", false
	}
	text := strings.TrimSpace(blocks[0].Text.Text)
	for _, command := range s.commands {
		arg, ok := strings.CutPrefix(text, "/"+command.Name)
		if ok && (arg == "" || strings.HasPrefix(arg, " ") || strings.HasPrefix(arg, "\t")) {
			return command.Name, strings.TrimSpace(arg), true
		}
	}
	return "", "", false
}

func (t *Turn) control(ctx context.Context, name, arg string) error {
	c, err := t.server.readConfig(ctx, t.Session, (name == "model" || name == "effort") && arg == "--refresh")
	if err != nil {
		return err
	}
	show := arg == "" || arg == "--refresh"
	var reply string
	switch name {
	case "model":
		if !show {
			err = c.chooseModel(arg)
		}
		reply = c.describeModel(show)
	case "effort":
		if !show {
			err = c.selectValue("effort", arg)
		}
		reply = c.describeEffort(show)
	default:
		err = t.chooseTarget(ctx, &c, arg, show)
		reply = t.describeTarget(c, show)
	}
	if err != nil {
		var req *acp.RequestError
		if errors.As(err, &req) {
			return t.Emit(ctx, acp.UpdateAgentMessageText(req.Message))
		}
		return err
	}
	if err := t.server.db.Configure(ctx, t.Session, t.Cwd, c.selected, c.selection()); err != nil {
		return err
	}
	return t.confirm(ctx, c, reply)
}

func (c *configuration) chooseModel(arg string) error {
	if _, _, ok := c.findModel(arg); ok {
		return c.selectValue("model", arg)
	}
	var id string
	for _, m := range c.models {
		if m.Name != arg {
			continue
		}
		if id != "" {
			return acp.NewRequestError(-32602, "存在同名模型，请使用模型 ID。", nil)
		}
		id = m.ID
	}
	return c.selectValue("model", id)
}

func (c configuration) describeModel(show bool) string {
	current := "默认（跟随官方 CLI）"
	if c.model.ID != "" {
		current = inline(c.model.ID)
	}
	var b strings.Builder
	b.WriteString("**当前模型** · " + current)
	if len(c.model.Levels) > 0 {
		b.WriteString(" · " + c.describeEffort(false))
	}
	if c.modelLocked {
		b.WriteString("\n\n" + lockedModel)
	}
	if show {
		b.WriteString("\n\n可选模型\n\n- " + inline("/model default"))
		for _, m := range c.models {
			b.WriteString("\n- " + inline("/model "+m.ID) + " · " + inline(m.Name))
		}
	}
	return b.String()
}

func (c configuration) describeEffort(show bool) string {
	if c.model.ID == "" {
		return "请先用 /model 选择具体模型。"
	}
	if len(c.model.Levels) == 0 {
		return "当前模型没有可选的思考等级。"
	}
	current := c.effort
	if current == "" {
		current = defaultValue
	}
	var b strings.Builder
	b.WriteString("**思考等级** · " + inline(current))
	if show {
		b.WriteString("\n")
		for _, level := range c.model.Levels {
			b.WriteString("\n- " + inline("/effort "+level.ID))
		}
	}
	return b.String()
}

func (t *Turn) chooseTarget(ctx context.Context, c *configuration, arg string, show bool) error {
	if !show && !catalog.ValidName(arg) {
		return acp.NewRequestError(-32602, "请将目标名称或 ID 单独写在一行，下一条消息再发送任务。", nil)
	}
	if target, found := c.find(arg); found {
		return c.selectTarget(target)
	}
	if c.id == "project" && uuid.Validate(arg) == nil || c.id == "env" && catalog.CodexID(arg) {
		return c.selectTarget(catalog.Target{Name: arg, ID: arg})
	}
	if arg != "" || len(c.targets) == 0 {
		targets, err := t.server.db.Refresh(ctx)
		if err != nil {
			return fmt.Errorf("刷新%s失败，%w", c.label, err)
		}
		c.targets = targets
	}
	if show {
		return nil
	}
	target, found := c.find(arg)
	if !found {
		return acp.NewRequestError(-32602, "没有找到这个"+c.label+"，当前选择未改变。", nil)
	}
	return c.selectTarget(target)
}

func (t *Turn) describeTarget(c configuration, show bool) string {
	var b strings.Builder
	b.WriteString(t.server.heading(c.selected.Name))
	if !show {
		return b.String()
	}
	if c.locked {
		b.WriteString("\n\n会话已绑定，切换目标请新建对话。")
	}
	prefix := "/" + string(c.id) + " "
	b.WriteString("\n\n可选目标\n\n- " + inline(prefix+defaultValue))
	for _, v := range c.targets {
		b.WriteString("\n- " + inline(prefix+v.Name))
	}
	return b.String()
}

func (t *Turn) confirm(ctx context.Context, c configuration, text string) error {
	update := acp.SessionUpdate{ConfigOptionUpdate: &acp.SessionConfigOptionUpdate{ConfigOptions: c.options()}}
	if err := t.server.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: t.ID, Update: update}); err != nil {
		return err
	}
	return t.Emit(ctx, acp.UpdateAgentMessageText(text))
}

func inline(s string) string { return "\x60" + strings.ReplaceAll(s, "\x60", "′") + "\x60" }

package agy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/buildkite/osc7501"
	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/agent"
)

func confirmDirectory(ctx context.Context, t *agent.Turn) error {
	opts := []acp.PermissionOption{
		{OptionId: "once", Kind: acp.PermissionOptionKindAllowOnce, Name: "仅本轮信任此目录"},
		{OptionId: "reject", Kind: acp.PermissionOptionKindRejectOnce, Name: "拒绝"},
	}
	key, err := t.Ask(ctx, "Trust this folder? "+t.Cwd, opts, acp.ToolCallId(fmt.Sprintf("agy-%d-trust", t.Number)))
	if err != nil {
		return err
	}
	if key != "once" {
		return context.Canceled
	}
	return nil
}

func (d *dialogue) blocked(ctx context.Context) error {
	if d.state.Kind == osc7501.KindAuth {
		return acp.NewAuthRequired("请先运行 agy login")
	}
	m := choices(d.p.Screen(false), d.state.Kind)
	if len(d.answered.options) > 0 && (len(m.options) == 0 || d.answered.equal(m)) {
		if time.Since(d.changed) > 15*time.Second {
			return errors.New("AGY 没有确认审批结果，已停止操作")
		}
		return nil
	}
	if len(m.options) == 0 || !m.equal(d.pending) {
		d.pending = m
		if time.Since(d.changed) > 5*time.Second {
			return errors.New("无法识别 agy 审批选项，已停止操作")
		}
		return nil
	}
	if err := d.ask(ctx, m); err != nil {
		return err
	}
	d.answered = m
	d.changed = time.Now()
	return nil
}

type menu struct {
	options []acp.PermissionOption
	keys    map[acp.PermissionOptionId]string
}

func (m menu) equal(other menu) bool {
	return slices.EqualFunc(m.options, other.options, func(a, b acp.PermissionOption) bool {
		return a.OptionId == b.OptionId && a.Name == b.Name && a.Kind == b.Kind
	})
}

func choices(frame string, kind string) menu {
	m := menu{keys: map[acp.PermissionOptionId]string{}}
	lines := strings.Split(frame, "\n")
	end := len(lines) - 1
	for end >= 0 && !strings.Contains(lines[end], "↑/↓") {
		end--
	}
	if end < 1 {
		return m
	}
	footer := lines[end]
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	start, selected := end, -1
	for start > 0 && strings.TrimSpace(lines[start-1]) != "" {
		start--
		if strings.HasPrefix(lines[start], "> ") {
			selected = start
		}
	}
	if selected < 0 {
		return m
	}
	for i := start; i < end; i++ {
		name := strings.TrimSpace(strings.TrimPrefix(lines[i], "> "))
		name = strings.TrimPrefix(name, strconv.Itoa(i-start+1)+". ")
		if name == "" || strings.HasPrefix(name, "Write-in") {
			continue
		}
		k := acp.PermissionOptionKindAllowOnce
		lower := strings.ToLower(name)
		switch {
		case strings.HasPrefix(lower, "no,") || lower == "no" || strings.HasPrefix(lower, "deny") || strings.HasPrefix(lower, "reject") || strings.HasPrefix(lower, "cancel"):
			k = acp.PermissionOptionKindRejectOnce
		case kind == osc7501.KindPermission && strings.Contains(lower, "always"):
			k = acp.PermissionOptionKindAllowAlways
		}
		id := acp.PermissionOptionId(strconv.Itoa(i - start + 1))
		m.options = append(m.options, acp.PermissionOption{OptionId: id, Name: name, Kind: k})
		m.keys[id] = strings.Repeat("\x1b[A", max(0, selected-i)) + strings.Repeat("\x1b[B", max(0, i-selected)) + "\r"
	}
	if strings.Contains(footer, "esc skip") {
		m.options = append(m.options, acp.PermissionOption{OptionId: "skip", Name: "跳过", Kind: acp.PermissionOptionKindRejectOnce})
		m.keys["skip"] = "\x1b"
	}
	return m
}

// TUI 清屏与重绘可能分属两次 PTY 写入。重新核对完整选项，再按当前光标位置计算按键。
func (d *dialogue) confirmMenu(ctx context.Context, offered menu) (menu, error) {
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(40 * time.Millisecond)
	defer tick.Stop()
	var previous menu
	changed := errors.New("审批选项已变化，已停止操作")
	for {
		select {
		case <-ctx.Done():
			return menu{}, context.Cause(ctx)
		case <-deadline.C:
			return menu{}, changed
		case r := <-d.p.Reports:
			if r.State != d.state.State || r.Kind != d.state.Kind || r.Msg != d.state.Msg {
				return menu{}, changed
			}
		case <-tick.C:
			current := choices(d.p.Screen(false), d.state.Kind)
			if len(current.options) > 0 && current.equal(previous) && maps.Equal(current.keys, previous.keys) {
				if !current.equal(offered) {
					return menu{}, changed
				}
				return current, nil
			}
			previous = current
		}
	}
}

func (d *dialogue) ask(ctx context.Context, m menu) error {
	d.questions++
	title := strings.TrimSpace(d.state.Msg)
	if title == "" {
		title = "Antigravity 请求确认"
	}
	opts := slices.Clone(m.options)
	trust := !d.sent && title == "Trust this folder?" && len(opts) == 2 && opts[0].Name == "Yes, I trust this folder" && opts[1].Name == "No, exit"
	if trust {
		title += " " + d.turn.Cwd
		opts[0].Kind = acp.PermissionOptionKindAllowAlways
		opts[0].Name = "始终信任此目录"
		opts = append([]acp.PermissionOption{{OptionId: "once", Kind: acp.PermissionOptionKindAllowOnce, Name: "仅本轮信任此目录"}}, opts...)
	}
	id := acp.ToolCallId(fmt.Sprintf("agy-%d-%d", d.turn.Number, d.questions))
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	go func() {
		select {
		case <-ctx.Done():
		case <-d.p.EOF:
			stop(errors.New("AGY 在等待审批时退出"))
		}
	}()
	selected, err := d.turn.Ask(ctx, title, opts, id)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		return err
	}
	current, err := d.confirmMenu(ctx, m)
	if err != nil {
		return err
	}
	if trust && selected == "once" {
		// 原生确认会保存信任。关闭当前提示，再以仅对本次生效的设置重启。
		if err := d.p.Keys(current.keys["2"]); err != nil {
			return err
		}
		return errTrustOnce
	}
	if current.keys[selected] == "" {
		return errors.New("无效的审批选项")
	}
	if err := d.p.Keys(current.keys[selected]); err != nil {
		return err
	}
	if trust && selected != "1" {
		return context.Canceled
	}
	if d.state.Kind == osc7501.KindQuestion {
		for _, opt := range opts {
			if opt.OptionId == selected {
				return d.turn.RecordAnswer(title, opt.Name)
			}
		}
	}
	return nil
}

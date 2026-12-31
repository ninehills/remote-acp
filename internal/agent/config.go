package agent

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/catalog"
	"github.com/ninehills/remote-acp/internal/store"
)

const (
	defaultValue = "default"
	lockedModel  = "Codex Cloud 续聊沿用线程的模型，请新建会话切换模型。"
	lockedTarget = "当前会话已绑定云端目标，请新建对话切换。"
)

type configuration struct {
	id          acp.SessionConfigId
	label       string
	selected    catalog.Target
	targets     []catalog.Target
	locked      bool
	model       string
	models      []catalog.Model
	modelLocked bool
}

func (s *server) dynamic() bool { return !s.db.Scope().Fixed() }

func (s *server) kind() (acp.SessionConfigId, string) {
	if s.db.Scope().Backend == "codex" {
		return "env", "Codex 云环境"
	}
	return "project", "AGY 远端项目"
}

func (s *server) readConfig(ctx context.Context, session store.Session, refreshModels bool) (configuration, error) {
	c := configuration{
		model:       session.Model,
		selected:    catalog.Target{Name: session.Choice, ID: session.Target},
		locked:      session.Remote != "",
		modelLocked: session.Remote != "" && s.db.Scope().Backend == "codex",
	}
	var err error
	c.models, err = s.db.Models(ctx, refreshModels)
	if err != nil || !s.dynamic() {
		return c, err
	}
	c.id, c.label = s.kind()
	c.targets, err = s.db.Targets(ctx)
	return c, err
}

func (s *server) config(ctx context.Context, session store.Session, initial []acp.InitialSessionConfigOption) (configuration, error) {
	c, err := s.readConfig(ctx, session, false)
	if err != nil {
		return c, err
	}
	seen := make(map[acp.SessionConfigId]bool, len(initial))
	for _, entry := range initial {
		var id acp.SessionConfigId
		switch {
		case entry.ValueId != nil:
			id = entry.ValueId.ConfigId
		case entry.Boolean != nil:
			id = entry.Boolean.ConfigId
		}
		if id == "" || seen[id] {
			return c, acp.NewInvalidParams("初始配置缺少 configId 或 configId 重复")
		}
		seen[id] = true
		if entry.ValueId != nil {
			// ACP 允许客户端复用过期的初始选项。显式切换时才返回校验错误。
			_ = c.selectValue(id, string(entry.ValueId.Value))
		}
	}
	return c, nil
}

func (c *configuration) selectValue(id acp.SessionConfigId, value string) error {
	if id == "model" {
		model, ok := c.findModel(value)
		if !ok {
			return acp.NewRequestError(-32602, "模型不在官方列表中，请用 /model --refresh 刷新。", nil)
		}
		if c.modelLocked && model != c.model {
			return acp.NewRequestError(-32602, lockedModel, nil)
		}
		c.model = model
		return nil
	}
	target, ok := c.find(value)
	if !ok || c.id == "" || c.id != id {
		return acp.NewInvalidParams("未知的配置项或目标")
	}
	return c.selectTarget(target)
}

func (c *configuration) selectTarget(target catalog.Target) error {
	if c.locked && target.Name != c.selected.Name {
		return acp.NewRequestError(-32602, lockedTarget, nil)
	}
	c.selected = target
	return nil
}

func (c configuration) find(name string) (catalog.Target, bool) {
	if name == defaultValue {
		return catalog.Target{}, true
	}
	if name != "" && c.selected.Name == name {
		return c.selected, true
	}
	for _, t := range c.targets {
		if t.Name == name {
			return t, true
		}
	}
	return catalog.Target{}, false
}

func (c configuration) findModel(id string) (string, bool) {
	if id == defaultValue {
		return "", true
	}
	if id == "" {
		return "", false
	}
	for _, m := range c.models {
		if m.ID == id {
			return id, true
		}
	}
	return id, id == c.model
}

func (c configuration) options() []acp.SessionConfigOption {
	hint := "选择云端任务使用的模型"
	if c.modelLocked {
		hint = lockedModel
	}
	models := acp.SessionConfigSelectOptionsUngrouped{{Value: defaultValue, Name: "默认（跟随官方 CLI）"}}
	for _, m := range c.models {
		models = append(models, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(m.ID), Name: m.Name})
	}
	model := selectOption("model", "模型", hint, c.model, models)
	category := acp.SessionConfigOptionCategoryModel
	model.Select.Category = &category
	opts := []acp.SessionConfigOption{model}
	if c.id == "" {
		return opts
	}
	targets := acp.SessionConfigSelectOptionsUngrouped{{Value: defaultValue, Name: "默认"}}
	for _, t := range c.targets {
		if t.Name != defaultValue {
			targets = append(targets, acp.SessionConfigSelectOption{Value: acp.SessionConfigValueId(t.Name), Name: t.Name})
		}
	}
	hint = "可在首条云端任务前选择。新建对话可切换目标。"
	if c.locked {
		hint = lockedTarget
	}
	return append(opts, selectOption(c.id, c.label, hint, c.selected.Name, targets))
}

func selectOption(id acp.SessionConfigId, name, hint, selected string, values acp.SessionConfigSelectOptionsUngrouped) acp.SessionConfigOption {
	current := acp.SessionConfigValueId(defaultValue)
	if selected != "" {
		current = acp.SessionConfigValueId(selected)
		if !slices.ContainsFunc(values, func(v acp.SessionConfigSelectOption) bool { return v.Value == current }) {
			values = append(values, acp.SessionConfigSelectOption{Value: current, Name: selected})
		}
	}
	return acp.SessionConfigOption{Select: &acp.SessionConfigOptionSelect{
		Id: id, Type: "select", Name: name, Description: &hint, CurrentValue: current,
		Options: acp.SessionConfigSelectOptions{Ungrouped: &values},
	}}
}

func (s *server) UnstableSessionOptions(ctx context.Context, p acp.UnstableSessionOptionsRequest) (acp.UnstableSessionOptionsResponse, error) {
	session := store.Session{Remote: s.db.Scope().Remote}
	var resp acp.UnstableSessionOptionsResponse
	if !filepath.IsAbs(p.Cwd) || slices.ContainsFunc(p.AdditionalDirectories, func(dir string) bool { return !filepath.IsAbs(dir) }) {
		return resp, acp.NewInvalidParams("cwd 和附加目录需要绝对路径")
	}
	if p.SessionId != nil {
		var err error
		session, err = s.db.Get(ctx, *p.SessionId)
		if err != nil {
			return resp, err
		}
	}
	c, err := s.readConfig(ctx, session, false)
	if err != nil {
		return resp, err
	}
	resp.ConfigOptions = c.options()
	return resp, nil
}

func (s *server) SetSessionConfigOption(ctx context.Context, p acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	var resp acp.SetSessionConfigOptionResponse
	v := p.ValueId
	if v == nil {
		return resp, acp.NewInvalidParams("请选择列表中的目标")
	}
	session, err := s.db.Get(ctx, v.SessionId)
	if err != nil {
		return resp, err
	}
	c, err := s.readConfig(ctx, session, false)
	if err != nil {
		return resp, err
	}
	if err := c.selectValue(v.ConfigId, string(v.Value)); err != nil {
		return resp, err
	}
	if err := s.db.Configure(ctx, session, session.Cwd, c.selected, c.model); err != nil {
		return resp, err
	}
	resp.ConfigOptions = c.options()
	return resp, nil
}

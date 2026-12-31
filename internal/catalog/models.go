package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Model struct {
	ID, Name      string
	Levels        []Level
	DefaultEffort string
}

type Level struct {
	ID          string
	NativeModel string
}

func (l Level) Label() string {
	if l.ID == "xhigh" {
		return "XHigh"
	}
	first, rest := utf8.DecodeRuneInString(l.ID)
	return string(unicode.ToUpper(first)) + l.ID[rest:]
}

type Selection struct {
	Model, Effort string
}

func (m Model) Level(id string) (Level, bool) {
	for _, level := range m.Levels {
		if level.ID == id {
			return level, true
		}
	}
	return Level{}, false
}

func (m Model) Selection(effort string) Selection {
	if level, ok := m.Level(effort); ok && level.NativeModel != "" {
		return Selection{Model: level.NativeModel}
	}
	return Selection{Model: m.ID, Effort: effort}
}

func Lookup(models []Model, id string) (Model, string, bool) {
	for _, m := range models {
		if m.ID == id {
			return m, "", true
		}
		for _, level := range m.Levels {
			if level.NativeModel != "" && level.NativeModel == id {
				return m, level.ID, true
			}
		}
	}
	return Model{}, "", false
}

func Models(ctx context.Context, backend string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	args := []string{"debug", "models"}
	if backend == "agy" {
		args = []string{"--remote-agent", "models"}
	}
	cmd := exec.CommandContext(ctx, backend, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.New("无法读取 " + backend + " 模型列表，请检查官方 CLI 版本和登录状态")
	}
	var list []Model
	if backend == "codex" {
		var result struct {
			Models []struct {
				Slug       string `json:"slug"`
				Name       string `json:"display_name"`
				Visibility string `json:"visibility"`
				Default    string `json:"default_reasoning_level"`
				Levels     []struct {
					Effort string `json:"effort"`
				} `json:"supported_reasoning_levels"`
			} `json:"models"`
		}
		if json.Unmarshal(out, &result) != nil {
			return nil, errors.New("无法解析 Codex 模型列表")
		}
		for _, item := range result.Models {
			if item.Visibility != "list" {
				continue
			}
			m := Model{ID: item.Slug, Name: item.Name}
			for _, level := range item.Levels {
				id := level.Effort
				if !ValidName(id) || id == "default" || strings.ContainsFunc(id, unicode.IsSpace) {
					continue
				}
				if _, exists := m.Level(id); !exists {
					m.Levels = append(m.Levels, Level{ID: id})
				}
			}
			if _, ok := m.Level(item.Default); ok {
				m.DefaultEffort = item.Default
			}
			list = append(list, m)
		}
	} else {
		for line := range strings.SplitSeq(string(out), "\n") {
			id, name, ok := strings.Cut(line, "\t")
			if ok {
				list = append(list, Model{ID: strings.TrimSpace(id), Name: strings.TrimSpace(name)})
			}
		}
	}
	if len(list) == 0 {
		return nil, errors.New(backend + " 未返回可选模型")
	}
	seen := map[string]bool{"default": true}
	for i, m := range list {
		if !ValidName(m.ID) || strings.ContainsFunc(m.ID, unicode.IsSpace) || seen[m.ID] {
			return nil, errors.New(backend + " 返回了无效或重复的模型 ID")
		}
		seen[m.ID] = true
		if !ValidName(m.Name) {
			list[i].Name = m.ID
		}
	}
	if backend == "agy" {
		return groupAGY(list, seen), nil
	}
	return list, nil
}

// Orchestrator (Neon) 也有括号后缀。只合并名称和 ID 都标明相同等级的变体。
func groupAGY(raw []Model, ids map[string]bool) []Model {
	order := []string{"minimal", "low", "medium", "high", "xhigh", "max", "ultra"}
	groups := make(map[string]*Model)
	bases := make([]string, len(raw))
	for i, m := range raw {
		k := strings.LastIndexByte(m.ID, '-')
		if k <= 0 {
			continue
		}
		base, level := m.ID[:k], m.ID[k+1:]
		if ids[base] || !slices.Contains(order, level) {
			continue
		}
		name, ok := strings.CutSuffix(m.Name, " ("+(Level{ID: level}).Label()+")")
		if !ok || !ValidName(name) {
			continue
		}
		group := groups[base]
		if group == nil {
			group = &Model{ID: base, Name: name, DefaultEffort: level}
			groups[base] = group
		}
		if group.Name != name {
			continue
		}
		if level == "medium" {
			group.DefaultEffort = level
		}
		group.Levels = append(group.Levels, Level{ID: level, NativeModel: m.ID})
		bases[i] = base
	}
	var result []Model
	for i, m := range raw {
		base := bases[i]
		group := groups[base]
		if group == nil || len(group.Levels) < 2 {
			result = append(result, m)
			continue
		}
		if group.Levels[0].NativeModel == m.ID {
			result = append(result, *group)
		}
	}
	for _, model := range result {
		slices.SortFunc(model.Levels, func(a, b Level) int { return slices.Index(order, a.ID) - slices.Index(order, b.ID) })
	}
	return result
}

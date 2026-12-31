package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
	"unicode"
)

type Model struct {
	ID   string
	Name string
}

func Models(ctx context.Context, backend string) ([]Model, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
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
			} `json:"models"`
		}
		if json.Unmarshal(out, &result) != nil {
			return nil, errors.New("无法解析 Codex 模型列表")
		}
		for _, item := range result.Models {
			if item.Visibility == "list" {
				list = append(list, Model{ID: item.Slug, Name: item.Name})
			}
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
	return list, nil
}

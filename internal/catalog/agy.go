package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"

	"github.com/ninehills/remote-acp/internal/terminal"
)

func projects(ctx context.Context, dir string) ([]string, error) {
	settings, err := json.Marshal(map[string]any{
		"trustedWorkspaces": []string{dir}, "altScreenMode": "never", "agentViewOnStart": false,
		"showTips": false, "showFeedbackSurvey": false, "notifications": true,
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("agy", "--remote-agent", "--settings", string(settings))
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "AGY_CLI_OSC7501=on", "AGY_CLI_OSC94=off")
	p, err := terminal.Open(cmd)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.Close() }()
	if _, err = wait(ctx, p, func(s string) bool { return strings.Contains(s, "remote · ") && strings.Contains(s, "\n>") }); err != nil {
		return nil, err
	}
	if err = p.Keys("/projects"); err != nil {
		return nil, err
	}
	if _, err = wait(ctx, p, func(s string) bool { return strings.Contains(s, "> /projects") }); err != nil {
		return nil, err
	}
	if err = p.Keys("\r"); err != nil {
		return nil, err
	}
	screen, err := wait(ctx, p, stable(func(s string) bool {
		return strings.Contains(s, "Type to search projects") && strings.Contains(s, "  current") && strings.Contains(s, "esc close")
	}))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "> "))
		if !strings.HasPrefix(line, "● ") && !strings.HasPrefix(line, "○ ") {
			continue
		}
		name := strings.TrimSpace(strings.TrimSuffix(line[len("● "):], "  current"))
		if !ValidName(name) || strings.HasSuffix(name, "…") {
			return nil, errors.New("远端项目名无法完整读取，请使用项目 ID")
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("未能读取 agy 远端项目列表")
	}
	_ = p.Keys("\x1b")
	return names, nil
}

package agy

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/terminal"
)

func start(t *agent.Turn, pipe, line string, trustOnce bool) (*terminal.Console, error) {
	config := map[string]any{
		"agentViewOnStart": false, "altScreenMode": "never", "notifications": true,
		"showTips": false, "showFeedbackSurvey": false, "showThinking": false,
		"statusLine": map[string]any{"type": "command", "enabled": true, "command": line},
	}
	if trustOnce {
		config["trustedWorkspaces"] = []string{t.Cwd}
	}
	settings, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	args := []string{"--remote-agent", "--settings", string(settings)}
	if t.Model != "" {
		args = append(args, "--model", t.Model)
	}
	if t.Target != "" {
		args = append(args, "--project", t.Target)
	}
	if t.Remote != "" {
		args = append(args, "--conversation", t.Remote)
	}
	cmd := exec.Command("agy", args...)
	cmd.Dir = t.Cwd
	cmd.Env = append(cmd.Environ(), "AGY_CLI_OSC7501=on", "AGY_CLI_OSC94=off", "REMOTE_ACP_STATUS_PIPE="+pipe)
	return terminal.Open(cmd)
}

func paste(ctx context.Context, p *terminal.Console, prompt string) error {
	if err := p.Keys("\x1b[200~" + prompt + "\x1b[201~"); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(120 * time.Millisecond):
		return p.Keys("\r")
	}
}

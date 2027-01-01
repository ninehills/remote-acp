package codex

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/terminal"
)

// 长时间闲置后，thread.started 可能早于云端工作区就绪。先打开原线程，
// 不在终端中输入消息。实际提交始终只走 exec --cloud --json resume。
func prepareResume(ctx context.Context, t *agent.Turn) {
	if ctx.Err() != nil || uuid.Validate(t.Remote) != nil {
		return
	}
	cmd := exec.Command("codex", "resume", "--cloud", "--no-alt-screen", t.Remote)
	cmd.Dir = t.Cwd
	p, err := terminal.Open(cmd)
	if err != nil {
		return
	}
	defer p.Detach()
	ctx, stop := context.WithTimeout(ctx, 25*time.Second)
	defer stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var ready <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.EOF:
			return
		case <-ready:
			return
		case <-tick.C:
			screen := p.Screen(false)
			i := strings.LastIndex(screen, "›")
			if i < 0 {
				continue
			}
			footer := strings.ToLower(screen[i:])
			if strings.Contains(footer, "sign in to chatgpt") || strings.Contains(footer, "trust this folder") {
				return
			}
			if strings.Contains(footer, "gpt-") || strings.Contains(footer, "? for shortcuts") {
				// 预览已加载时云端仍可能正在恢复，给它留出启动时间。
				tick.Stop()
				ready = time.After(3 * time.Second)
			}
		}
	}
}

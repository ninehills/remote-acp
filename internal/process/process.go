package process

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

func Watch(ctx context.Context, cmd *exec.Cmd) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		// Codex 收到 SIGINT 后可能还要等待云端完成 turn/start 和 turn/interrupt。
		grace := 3500 * time.Millisecond
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGKILL} {
			if syscall.Kill(-cmd.Process.Pid, sig) != nil {
				return
			}
			if sig == syscall.SIGKILL {
				return
			}
			select {
			case <-done:
				return
			case <-time.After(grace):
			}
			grace = 600 * time.Millisecond
		}
	}()
	return func() {
		close(done)
		if ctx.Err() != nil || !cmd.ProcessState.Success() {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
}

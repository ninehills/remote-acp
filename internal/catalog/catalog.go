package catalog

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/ninehills/remote-acp/internal/terminal"
)

type Target struct {
	Name string
	ID   string
}

func ValidName(s string) bool {
	return s != "" && !strings.HasPrefix(s, "-") && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func stable(ready func(string) bool) func(string) bool {
	var last string
	return func(screen string) bool {
		unchanged := screen == last
		last = screen
		return unchanged && ready(screen)
	}
}

func wait(ctx context.Context, p *terminal.Console, ready func(string) bool) (string, error) {
	tick := time.NewTicker(120 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-p.EOF:
			return "", errors.New("官方 CLI 已退出，请检查版本和登录状态")
		case <-p.Reports:
		case <-tick.C:
			s := p.Screen(false)
			if ready(s) {
				return s, nil
			}
			if strings.Contains(s, "Trust this folder?") || strings.Contains(s, "Sign in to ChatGPT") {
				return "", errors.New("请先在官方 CLI 中完成登录或目录确认")
			}
		}
	}
}

func Discover(ctx context.Context, backend string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 100*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "remote-acp-list-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if backend == "agy" {
		return projects(ctx, dir)
	}
	p, err := openCodex(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = p.Close() }()
	return environments(ctx, p, "")
}

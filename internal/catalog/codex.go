package catalog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/terminal"
)

var environmentID = regexp.MustCompile(`^asenvcfg_[a-zA-Z0-9_-]+$`)

func CodexID(s string) bool {
	if scope, id, ok := strings.Cut(s, "~"); ok {
		if uuid.Validate(scope) != nil {
			return false
		}
		s = id
	}
	return environmentID.MatchString(s)
}

func openCodex(ctx context.Context, dir string) (*terminal.Console, error) {
	cmd := exec.Command("codex", "--cloud", "--no-alt-screen")
	cmd.Dir = dir
	p, err := terminal.Open(cmd)
	if err != nil {
		return nil, err
	}
	_, err = wait(ctx, p, func(s string) bool {
		return strings.Contains(s, "Cloud - ") && strings.Contains(s, " e change") && !strings.Contains(s, "Connecting to Cloud")
	})
	if err != nil {
		_ = p.Close()
		return nil, err
	}
	return p, nil
}

func environments(ctx context.Context, p *terminal.Console, desired string) ([]string, error) {
	if err := p.Keys("\x18e"); err != nil {
		return nil, err
	}
	s, err := wait(ctx, p, stable(func(s string) bool {
		return strings.Contains(s, "Cloud environment") && strings.Contains(s, "enter select") && !strings.Contains(s, "Loading saved environments")
	}))
	if err != nil {
		return nil, err
	}
	if !strings.Contains(s, "Use the default environment") || strings.Contains(s, "You can still use Default") {
		return nil, errors.New("未能读取 Codex 的已发布环境")
	}
	var names []string
	first := ""
	for {
		var selected, match string
		visible := map[string]bool{}
		for _, line := range strings.Split(s, "\n") {
			t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "› "))
			if strings.HasPrefix(strings.TrimSpace(line), "› ") {
				selected = t
			}
			for _, suffix := range []string{"  Personal environment", "  Workspace environment"} {
				name, ok := strings.CutSuffix(t, suffix)
				name = strings.TrimSpace(name)
				if !ok {
					continue
				}
				if !ValidName(name) || strings.HasSuffix(name, "…") {
					return nil, errors.New("云环境名无法完整读取，请使用完整环境 ID")
				}
				if visible[name] {
					return nil, errors.New("存在同名的云环境，请使用完整环境 ID")
				}
				visible[name] = true
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
				if t == selected {
					match = name
				}
			}
		}
		if desired != "" && desired == match {
			return names, p.Keys("\r")
		}
		if selected == "" || len(names) == 0 || selected == first {
			break
		}
		if first == "" {
			first = selected
		}
		if err := p.Keys("\x1b[B"); err != nil {
			return nil, err
		}
		previous := s
		changed, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
		s, err = wait(changed, p, func(frame string) bool {
			return frame != previous && strings.Contains(frame, "enter select") && strings.Contains(frame, "› ")
		})
		stop()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if desired != "" {
		return nil, errors.New("未找到同名的已发布 Codex 环境，请刷新环境列表")
	}
	return names, nil
}

func ResolveCodex(ctx context.Context, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 180*time.Second)
	defer cancel()
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "remote-acp", "selector")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	lock, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Close() }()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	p, err := openCodex(ctx, dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = p.Close() }()
	selected := func(s string) bool {
		return strings.Contains(s, "Cloud - "+name+"  ") && !strings.Contains(s, "Connecting to Cloud")
	}
	if !selected(p.Screen(false)) {
		if _, err = environments(ctx, p, name); err != nil {
			return "", err
		}
		if _, err = wait(ctx, p, selected); err != nil {
			return "", err
		}
	}
	return preference(dir)
}

// 官方选择器把完整 ID 存入当前目录的偏好。只读取 remote-acp 专用目录对应的小节。
func preference(dir string) (string, error) {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".codex")
	}
	f, err := os.Open(filepath.Join(root, "config.toml"))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	section := fmt.Sprintf("[tui.default_cloud_environments.%q]", dir)
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 4<<20)
	var id string
	inside := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			inside = line == section
			continue
		}
		if !inside || !strings.HasPrefix(line, "\"") {
			continue
		}
		_, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val, e := strconv.Unquote(strings.TrimSpace(v))
		if e != nil || !CodexID(val) || id != "" {
			return "", errors.New("当前目录的 Codex 环境偏好不唯一，请使用完整环境 ID")
		}
		id = val
	}
	if err = sc.Err(); err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("官方 CLI 未保存所选环境 ID，请使用完整环境 ID")
	}
	return id, nil
}

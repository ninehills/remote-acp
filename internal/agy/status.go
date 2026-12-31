package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/agent"
)

type metadata struct {
	Conversation string `json:"conversation_id"`
	Model        struct {
		ID     string `json:"id"`
		Bucket string `json:"quota_bucket"`
	} `json:"model"`
	Context struct {
		Size int64    `json:"context_window_size"`
		Used *float64 `json:"used_percentage"`
	} `json:"context_window"`
	VCS *struct {
		Branch string `json:"branch"`
	} `json:"vcs,omitempty"`
}

func StatusLine() error {
	var m metadata
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&m); err != nil {
		return err
	}
	f, err := os.OpenFile(os.Getenv("REMOTE_ACP_STATUS_PIPE"), os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return os.ErrInvalid
	}
	return json.NewEncoder(f).Encode(m)
}

func newStatus(dir string) (*os.File, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, "status")
	if err = syscall.Mkfifo(path, 0600); err != nil {
		return nil, "", err
	}
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	command := "'" + strings.ReplaceAll(exe, "'", "'\\''") + "' status-line"
	return f, command, nil
}

// macOS 上 Go 不会为 FIFO 注册 kqueue，按终端刷新节奏读取完整的状态行。
func (m *metadata) read(pipe *os.File) error {
	var buf [65536]byte
	for {
		n, err := syscall.Read(int(pipe.Fd()), buf[:])
		if err == syscall.EAGAIN || (n == 0 && err == nil) {
			return nil
		}
		if err != nil {
			return err
		}
		for line := range bytes.SplitSeq(buf[:n], []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			var next metadata
			if err := json.Unmarshal(line, &next); err != nil {
				return err
			}
			*m = next
		}
	}
}

func (m metadata) usage(ctx context.Context, t *agent.Turn) error {
	if m.Context.Size <= 0 || m.Context.Used == nil || *m.Context.Used < 0 || *m.Context.Used > 100 {
		return nil
	}
	fields := map[string]any{"model": m.Model.ID, "quota_bucket": m.Model.Bucket}
	if m.VCS != nil {
		fields["vcs"] = m.VCS
	}
	meta, err := acp.NewMeta(map[string]any{"remote-acp/agy": fields})
	if err != nil {
		return err
	}
	used := int64(math.Round(float64(m.Context.Size) * *m.Context.Used / 100))
	return t.Emit(ctx, acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{Size: m.Context.Size, Used: used, Meta: meta}})
}

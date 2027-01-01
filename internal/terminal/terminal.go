package terminal

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/buildkite/osc7501"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/vt" //nolint:staticcheck // 使用指定的 x/vt 终端实现。
	"github.com/creack/pty"
)

const width = 200
const height = 86

type Console struct {
	cmd     *exec.Cmd
	pt      *os.File
	vt      *vt.Emulator
	mu      sync.Mutex
	Reports chan osc7501.Report
	EOF     chan struct{}
	drained chan struct{}
	quit    chan struct{}
	err     error
}

func Open(cmd *exec.Cmd) (*Console, error) {
	cmd.Env = append(cmd.Environ(), "TERM=xterm-256color")
	pt, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: height, Cols: width})
	if err != nil {
		return nil, err
	}
	p := &Console{
		cmd: cmd, pt: pt, vt: vt.NewEmulator(width, height),
		Reports: make(chan osc7501.Report, 64), EOF: make(chan struct{}),
		quit: make(chan struct{}), drained: make(chan struct{}),
	}
	p.vt.SetScrollbackSize(8192)
	go func() { _, _ = io.Copy(pt, p.vt) }()
	go p.read()
	go func() {
		p.err = cmd.Wait()
		if p.err != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		close(p.EOF)
	}()
	return p, nil
}

func (p *Console) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.vt.Write(b)
}

func (p *Console) read() {
	sc := &osc7501.Scanner{W: p, OnQuery: func() { _ = p.Keys(osc7501.Query) }, OnReport: func(r osc7501.Report) {
		if r.App != "" && r.App != "antigravity" {
			return
		}
		select {
		case p.Reports <- r:
		case <-p.quit:
		}
	}}
	_, _ = io.Copy(sc, p.pt)
	close(p.drained)
}

func (p *Console) Screen(history bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !history {
		return strings.TrimRight(p.vt.String(), " \n\r")
	}
	var b strings.Builder
	echo := false
	// agy 对整段用户输入使用粗体，包括自动折行和空行的两个缩进单元格。
	write := func(line string, first *uv.Cell) {
		if echo && first != nil && first.Style.Attrs&uv.AttrBold != 0 && (line == "" || strings.HasPrefix(line, "  ")) {
			return
		}
		echo = strings.HasPrefix(line, "> ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	for i, l := range p.vt.Scrollback().Lines() {
		write(l.String(), p.vt.ScrollbackCellAt(0, i))
	}
	for y, l := range strings.Split(p.vt.String(), "\n") {
		write(l, p.vt.CellAt(0, y))
	}
	return strings.TrimRight(b.String(), " \n\r")
}

func (p *Console) Keys(s string) error {
	_, err := io.WriteString(p.pt, s)
	return err
}

func (p *Console) Close() error {
	return p.close(true)
}

// 只断开本地终端。Ctrl+C 可能中断其他客户端正在执行的远端任务。
func (p *Console) Detach() {
	_ = p.close(false)
}

func (p *Console) close(interrupt bool) error {
	close(p.quit)
	defer func() { _ = p.vt.Close() }()
	defer func() { _ = p.pt.Close() }()
	if interrupt {
		_ = p.Keys("\x03")
		_ = p.Keys("\x03")
	} else {
		select {
		case <-p.EOF:
		default:
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
		}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		select {
		case <-p.EOF:
			select {
			case <-p.drained:
				return p.err
			case <-time.After(400 * time.Millisecond):
				_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
				return errors.New("CLI 退出后仍有进程占用终端")
			}
		case <-time.After(1200 * time.Millisecond):
			_ = syscall.Kill(-p.cmd.Process.Pid, sig)
		}
	}
	_ = p.pt.Close()
	<-p.EOF
	return errors.New("CLI 退出超时")
}

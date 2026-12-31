package tests

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "codex" && os.Getenv("REMOTE_ACP_PTY_TEST") == "tck" {
		runTCKCodex()
		return
	}
	if filepath.Base(os.Args[0]) == "agy" && os.Getenv("REMOTE_ACP_PTY_TEST") != "" {
		runTerminal()
		return
	}
	if os.Getenv("REMOTE_ACP_TEST_BINARY") != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "remote-acp-test-")
	if err != nil {
		panic(err)
	}
	binary := filepath.Join(dir, "remote-acp")
	cmd := exec.Command("go", "build", "-trimpath", "-o", binary, "../cmd/remote-acp")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(dir)
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Setenv("REMOTE_ACP_TEST_BINARY", binary); err != nil {
		panic(err)
	}
	status := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(status)
}

func TestConcurrentStart(t *testing.T) {
	commandFixture(t, "codex", "exit 1")
	commandFixture(t, "agy", "exit 1")
	db := filepath.Join(t.TempDir(), "本地 会话?#.sqlite")
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			c := start(t, db, t.TempDir(), []string{"codex", "agy"}[i%2])
			c.newSession()
			c.send(3, "session/list", object{"cwd": c.cwd})
			res, _ := c.read(3)
			list := res["sessions"].([]any)
			if len(list) != 1 || list[0].(object)["sessionId"] != c.session {
				t.Fatal(res)
			}
		})
	}
	t.Cleanup(func() {
		if info, err := os.Stat(db); err != nil || info.Size() == 0 || info.Mode().Perm() != 0600 {
			t.Errorf("数据库文件或权限错误 %v %v", info, err)
		}
	})
}

package tests

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	bin := os.Getenv("REMOTE_ACP_TEST_BINARY")
	db := filepath.Join(t.TempDir(), "unused.sqlite")
	t.Setenv("REMOTE_ACP_DB", db)
	out, err := exec.Command(bin, "--version").Output()
	if err != nil || !strings.HasPrefix(string(out), "remote-acp ") {
		t.Fatalf("版本标识 %q %v", out, err)
	}
	for _, args := range [][]string{
		{"codex", "--refresh", "--list-models"},
		{"agy", "--conversation", "id", "--refresh"},
		{"codex", "--thread", "-bad"},
		{"agy", "--project", "a\nb"},
		{"codex", "--project", "unexpected"},
	} {
		cmd := exec.Command(bin, args...)
		stdout, err := cmd.Output()
		if err == nil || len(stdout) != 0 {
			t.Fatalf("无效参数 %v 输出 %q, %v", args, stdout, err)
		}
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("无效参数创建了数据库")
	}
}

func TestRemoteSessionScope(t *testing.T) {
	for _, tc := range []struct{ backend, flag string }{
		{"codex", "--thread"},
		{"agy", "--conversation"},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			dir := commandFixture(t, tc.backend, "exit 9")
			db := filepath.Join(dir, "sessions.sqlite")
			open := func(id string) *client {
				return start(t, db, dir, tc.backend, tc.flag, id)
			}
			a := open("first")
			a.newSession()
			a.close()
			b := open("second")
			b.newSession()
			b.send(3, "session/list", object{})
			r, _ := b.read(3)
			list := r["sessions"].([]any)
			if len(list) != 1 || list[0].(object)["sessionId"] != b.session {
				t.Fatal("列出其他远端会话", list)
			}
			b.send(4, "session/load", object{"cwd": dir, "sessionId": a.session, "mcpServers": []any{}})
			b.failure(4, -32002)
			b.session = a.session
			b.prompt(5, "/model")
			b.failure(5, -32002)
			b.send(6, "session/options", object{"sessionId": a.session, "cwd": dir})
			b.failure(6, -32002)
			b.close()
			if updates := open("first").load(a.session); len(updates) != 0 {
				t.Fatal("跨会话写入记录", updates)
			}
		})
	}
}

func TestLoadRollback(t *testing.T) {
	dir := commandFixture(t, "agy", "exit 9")
	file := filepath.Join(dir, "models")
	if err := os.WriteFile(file, []byte("first\tModel A\nsecond\tModel B\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CATALOG", file)
	path := filepath.Join(dir, "sessions.sqlite")
	c := start(t, path, dir, "agy")
	c.newSession()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`INSERT INTO targets VALUES('agy','alpha','id');
		CREATE TRIGGER reject_model BEFORE INSERT ON session_models
		BEGIN SELECT RAISE(ABORT, 'test failure'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	c.send(3, "session/load", object{
		"cwd": t.TempDir(), "sessionId": c.session, "mcpServers": []any{},
		"configOptions": []object{{"configId": "project", "value": "alpha"}, {"configId": "model", "value": "first"}},
	})
	c.failure(3, -32603)
	c.close()
	d := start(t, path, dir, "agy")
	d.send(2, "session/list", object{"cwd": dir})
	r, _ := d.read(2)
	if len(r["sessions"].([]any)) != 1 {
		t.Fatal("配置失败后工作目录变化")
	}
	d.send(3, "session/options", object{"cwd": dir, "sessionId": c.session})
	r, _ = d.read(3)
	d.checkSelection(r, "project", "default", "alpha")
	d.checkSelection(r, "model", "default", "first")
}

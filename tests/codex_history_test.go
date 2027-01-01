package tests

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"
)

func TestCodexHistory(t *testing.T) {
	id := uuid.NewString()
	t.Setenv("TEST_THREAD", id)
	dir := commandFixture(t, "codex", `
if [ "$1" = resume ]; then
  [ "$*" = "resume --cloud --no-alt-screen $TEST_THREAD" ]
  echo resume >> calls
  stty raw -echo
  if [ -f hold ]; then
    echo $$ > connecting
  else
    printf '› Ask Codex to do anything\r\n gpt-example medium · /workspace\r\n'
  fi
  exec cat >> terminal-input
fi
input="$(cat)"
echo "$input" >> calls
if [ "$input" != first ]; then
  [ "$*" = "exec --cloud --json --skip-git-repo-check resume $TEST_THREAD -" ]
  [ -e terminal-input ]
fi
echo "{\"type\":\"thread.started\",\"thread_id\":\"$TEST_THREAD\"}"
echo '{"type":"turn.started"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	path := filepath.Join(dir, "history.sqlite")
	c := start(t, path, dir, "codex")
	c.newSession()
	c.prompt(3, "first")
	c.expect(3, "OK")
	c.close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("UPDATE sessions SET updated_at='2020-01-01T00:00:00Z' WHERE id=?", c.session); err != nil {
		t.Fatal(err)
	}
	d := start(t, path, dir, "codex")
	if history := d.load(c.session); len(history) != 2 {
		t.Fatal(history)
	}
	check := func(file, want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil || string(b) != want {
			t.Fatalf("%s %q %v", file, b, err)
		}
	}
	check("calls", "first\n")
	d.prompt(3, "old")
	d.expect(3, "OK")
	d.prompt(4, "warm")
	d.expect(4, "OK")
	check("calls", "first\nresume\nold\nwarm\n")
	check("terminal-input", "")
	if remote(t, path, d.session) != id {
		t.Fatal("续聊切换了原线程")
	}
	if err := os.WriteFile(filepath.Join(dir, "hold"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	imported := start(t, path, dir, "codex", "--thread", id)
	imported.newSession()
	imported.prompt(3, "cancel")
	pid := waitChild(t, filepath.Join(dir, "connecting"))
	imported.send(0, "session/cancel", object{"sessionId": imported.session})
	if result, _ := imported.read(3); result["stopReason"] != "cancelled" || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		t.Fatal("取消后仍在恢复原线程", result)
	}
	check("calls", "first\nresume\nold\nwarm\nresume\n")
	check("terminal-input", "")
}

func TestCodexSubmitFailure(t *testing.T) {
	id := uuid.NewString()
	t.Setenv("TEST_THREAD", id)
	dir := commandFixture(t, "codex", `
if [ "$1" = resume ]; then echo resume >> calls; exit 1; fi
input="$(cat)"
echo "$input" >> calls
if [ "$input" = missing ]; then
  echo 'Error: thread/resume failed: mutation outcome unknown; do not automatically retry: RpcStatus { code: 3, .. } (code -32000)' >&2
  exit 1
fi
echo "{\"type\":\"thread.started\",\"thread_id\":\"$TEST_THREAD\"}"
case "$input" in
  submit)
    printf '%09000d\n' 0 >&2
    echo "Error: Check Cloud thread $TEST_THREAD (message PRIVATE_SENTINEL) before retrying submission" >&2
    echo 'Caused by: turn/start failed: mutation outcome unknown; do not automatically retry: gRPC failed; request outcome may be unknown: RpcStatus { code: 9, .. } (code -32000)' >&2
    exit 1 ;;
  json)
    echo '{"type":"turn.failed","error":{"message":"turn/start failed: PRIVATE_SENTINEL RpcStatus { code: 9, .. }"}}'
    exit 1 ;;
  interrupted)
    echo '{"type":"turn.started"}'
    echo '{"type":"error","message":"PRIVATE_SENTINEL"}'
    exit 1 ;;
esac
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	path := filepath.Join(dir, "submit.sqlite")
	c := start(t, path, dir, "codex", "--thread", id)
	c.newSession()
	for i, tc := range []struct{ prompt, detail string }{
		{"submit", "turn/start，gRPC 9"}, {"json", "turn/start，gRPC 9"},
		{"missing", "thread/resume，gRPC 3"}, {"interrupted", "已开始本轮"},
	} {
		c.prompt(3+i, tc.prompt)
		c.failure(3+i, -32603)
		if !strings.Contains(c.out.Text(), tc.detail) || !strings.Contains(c.out.Text(), "codex resume --cloud "+id) {
			t.Fatal("错误上下文缺失", c.out.Text())
		}
	}
	c.prompt(7, "manual")
	c.expect(7, "OK")
	b, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil || string(b) != "resume\nsubmit\nresume\njson\nresume\nmissing\nresume\ninterrupted\nresume\nmanual\n" || remote(t, path, c.session) != id {
		t.Fatalf("错误后重复提交或切换线程 %q %v", b, err)
	}
}

package tests

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func commandFixture(t *testing.T, name, script string) string {
	t.Helper()
	dir := t.TempDir()
	const models = `case "$1 ${2:-}" in
  "debug models" | "--remote-agent models")
    if [ -n "${TEST_CATALOG:-}" ]; then cat "$TEST_CATALOG"; fi
    exit 0 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nset -eu\n"+models+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func (c *client) failure(id int, code float64) {
	c.t.Helper()
	if !c.out.Scan() {
		c.t.Fatal("缺少 ACP 错误响应")
	}
	var m object
	if json.Unmarshal(c.out.Bytes(), &m) != nil || m["id"] != float64(id) || m["error"] == nil || m["error"].(object)["code"] != code || strings.Contains(c.out.Text(), "PRIVATE_SENTINEL") {
		c.t.Fatal(c.out.Text())
	}
}

func TestCodexJSONL(t *testing.T) {
	dir := commandFixture(t, "codex", `
[ "$1 $2 $3" = "exec --cloud --json" ]
echo "$*" >> args
readback="$(cat)"
case "$readback" in
  malformed) echo "PRIVATE_SENTINEL" ; exit 0 ;;
  truncated) echo '{"type":"turn.started"}' ; exit 0 ;;
  failed) echo '{"type":"turn.failed","error":{"message":"PRIVATE_SENTINEL"}}' ; exit 0 ;;
  fatal) echo '{"type":"error","message":"PRIVATE_SENTINEL"}' ; echo '{"type":"turn.completed"}' ; exit 0 ;;
  crash) echo 'PRIVATE_SENTINEL' >&2 ; echo '{"type":"turn.completed"}' ; exit 4 ;;
  -*) ;;
  *) exit 9 ;;
esac
cat <<'EVENTS'
{"type":"thread.started","thread_id":"remote-test"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"w","type":"error","severity":"warning","message":"PRIVATE_SENTINEL"}}
{"type":"item.completed","item":{"id":"r","type":"reasoning","text":"摘要"}}
{"type":"item.started","item":{"id":"s","type":"command_execution","command":"pwd","status":"in_progress"}}
{"type":"item.completed","item":{"id":"s","type":"command_execution","command":"pwd","aggregated_output":"/workspace","exit_code":0,"status":"completed"}}
{"type":"item.updated","item":{"id":"a","type":"agent_message","text":"答"}}
{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"答案"}}
{"type":"turn.completed"}
EVENTS
`)
	db := filepath.Join(t.TempDir(), "test.sqlite")
	c := start(t, db, dir, "codex", "--env", "test-env")
	c.newSession()
	c.prompt(3, "--env 注入检查")
	u := c.expect(3, "答案")
	want := []string{"agent_thought_chunk", "tool_call", "tool_call_update", "agent_message_chunk", "agent_message_chunk"}
	var got []string
	for _, update := range u {
		got = append(got, update["sessionUpdate"].(string))
	}
	if !reflect.DeepEqual(got, want) || u[0]["content"].(object)["text"] != "摘要" || u[1]["status"] != "in_progress" || u[2]["status"] != "completed" || u[1]["toolCallId"] != u[2]["toolCallId"] {
		t.Fatal(u)
	}
	c.close()
	d := start(t, db, dir, "codex", "--env", "test-env")
	history := d.load(c.session)
	if !reflect.DeepEqual(history[1:], u) {
		t.Fatalf("工具和摘要回放不一致 %v", history)
	}
	d.prompt(3, "-test")
	v := d.expect(3, "答案")
	if v[1]["toolCallId"] == u[1]["toolCallId"] {
		t.Fatal("跨轮次工具 ID 冲突")
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil || !strings.Contains(string(args), "--env test-env -\n") || !strings.Contains(string(args), "resume remote-test -\n") || strings.Contains(string(args), "--env 注入") {
		t.Fatalf("进程参数 %v %s", err, args)
	}
	for n, text := range []string{"failed", "fatal", "crash", "malformed", "truncated"} {
		d.prompt(4+n, text)
		d.failure(4+n, -32603)
	}
	for _, args := range [][]string{{"codex", "--env", "other"}, {"agy", "--project", "test-env"}} {
		peer := start(t, db, dir, args...)
		peer.send(2, "session/load", object{"cwd": dir, "sessionId": c.session, "mcpServers": []any{}})
		peer.failure(2, -32002)
		peer.close()
	}
}

func waitChild(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		b, err := os.ReadFile(path)
		if pid, err2 := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && err2 == nil {
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("没有启动子进程")
	return 0
}

func TestStopAndQueue(t *testing.T) {
	for _, how := range []string{"cancel", "eof", "sigterm"} {
		t.Run(how, func(t *testing.T) {
			dir := commandFixture(t, "codex", `
cat >/dev/null
trap '' INT TERM
echo "started" >> starts
echo $$ > pid
exec sleep 30
`)
			c := start(t, filepath.Join(dir, "cancel.sqlite"), dir, "codex")
			c.newSession()
			c.prompt(3, "first")
			pid := waitChild(t, filepath.Join(dir, "pid"))
			c.prompt(4, "second")
			c.prompt(5, "third")
			started := time.Now()
			switch how {
			case "cancel":
				c.send(0, "session/cancel", object{"sessionId": c.session})
				for id := 3; id <= 5; id++ {
					r, _ := c.read(id)
					if r["stopReason"] != "cancelled" {
						t.Fatal(r)
					}
				}
			case "sigterm":
				if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			c.close()
			if time.Since(started) > 5*time.Second {
				t.Fatal("回收进程超时")
			}
			if !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
				t.Fatalf("发现残留子进程 %d", pid)
			}
			b, err := os.ReadFile(filepath.Join(dir, "starts"))
			if err != nil || string(b) != "started\n" {
				t.Fatalf("取消后仍有进程运行 %q", b)
			}
		})
	}
}

func TestCancelProcessTree(t *testing.T) {
	dir := commandFixture(t, "codex", `
cat >/dev/null
trap 'exit 0' TERM INT
sh -c 'trap "" TERM INT HUP; echo $$ > child; exec sleep 12' </dev/null >/dev/null 2>&1 &
wait
`)
	c := start(t, filepath.Join(dir, "tree.sqlite"), dir, "codex")
	c.newSession()
	c.prompt(3, "test")
	pid := waitChild(t, filepath.Join(dir, "child"))
	c.send(0, "session/cancel", object{"sessionId": c.session})
	r, _ := c.read(3)
	if r["stopReason"] != "cancelled" {
		t.Fatal(r)
	}
	expectGone(t, pid)
}

func expectGone(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatal("CLI 已退出，仍有后台进程")
}

func TestOutputDisconnect(t *testing.T) {
	dir := commandFixture(t, "codex", `
cat >/dev/null
echo $$ > pid
while [ ! -f send ];do sleep 0.02;done
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"answer"}}'
exec sleep 15
`)
	c := start(t, filepath.Join(dir, "output.sqlite"), dir, "codex")
	c.newSession()
	c.prompt(3, "test")
	pid := waitChild(t, filepath.Join(dir, "pid"))
	if err := c.reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "send"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	expectGone(t, pid)
	c.close()
}

func TestQueuedRequests(t *testing.T) {
	dir := commandFixture(t, "codex", `
prompt="$(cat)"
echo "$prompt" >> launched
if [ "$prompt" = first ]; then
  echo $$ > pid
  while [ ! -e continue ]; do sleep 0.025; done
elif [ "$prompt" = last ]; then
  case "$*" in *"resume thread-1 -"*) ;; *) exit 5 ;; esac
else
  exit 9
fi
echo '{"type":"thread.started","thread_id":"thread-1"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"ok"}}'
echo '{"type":"turn.completed"}'
`)
	db := filepath.Join(t.TempDir(), "queue.sqlite")
	c := start(t, db, dir, "codex")
	c.newSession()
	c.send(0, "session/prompt", object{"sessionId": c.session, "prompt": []object{{"type": "text", "text": "no-id"}}})
	c.prompt(3, "first")
	waitChild(t, filepath.Join(dir, "pid"))
	c.prompt(4, "stop")
	c.send(0, "$/cancel_request", object{"requestId": 4})
	c.prompt(5, "last")
	c.send(6, "session/load", object{"sessionId": c.session, "cwd": dir, "mcpServers": []any{}})
	if err := os.WriteFile(filepath.Join(dir, "continue"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.expect(3, "ok")
	r, u := c.read(4)
	if r["stopReason"] != "cancelled" || len(u) != 0 {
		t.Fatal("按请求 ID 取消失败")
	}
	c.expect(5, "ok")
	_, history := c.read(6)
	if len(history) != 4 {
		t.Fatal("排队回放未保持轮次边界", history)
	}
	started, err := os.ReadFile(filepath.Join(dir, "launched"))
	if err != nil || string(started) != "first\nlast\n" {
		t.Fatal("启动顺序错误", string(started), err)
	}
	c.close()
	newDir := t.TempDir()
	peer := start(t, db, newDir, "codex")
	if !reflect.DeepEqual(peer.load(c.session), history) {
		t.Fatal("切换工作目录后回放不一致")
	}
	peer.send(3, "session/list", object{"cursor": "unissued"})
	peer.failure(3, -32602)
	peer.send(4, "session/list", object{"cwd": newDir})
	list, _ := peer.read(4)
	if len(list["sessions"].([]any)) != 1 {
		t.Fatal("会话目录没有随 load 更新")
	}
}

func TestCodexBusyThread(t *testing.T) {
	dir := commandFixture(t, "codex", `
prompt="$(cat)"
echo "$prompt" >> starts
busy(){
 echo 'Error: remote thread already has an active turn' >&2
 exit 1
}
case "$prompt" in
  resume) if [ ! -f once ];then touch once;busy;fi ;;
  partial) echo '{"type":"turn.started"}';busy ;;
  unknown) echo 'other error' >&2;exit 1 ;;
  cancel) echo $$ > refused;busy ;;
esac
echo '{"type":"thread.started","thread_id":"remote-test"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"verified"}}'
echo '{"type":"turn.completed"}'
`)
	c := start(t, filepath.Join(dir, "busy.sqlite"), dir, "codex", "--thread", "remote-test")
	c.newSession()
	c.prompt(3, "resume")
	c.expect(3, "verified")
	for i, p := range []string{"partial", "unknown"} {
		c.prompt(4+i, p)
		c.failure(4+i, -32603)
	}
	c.prompt(6, "cancel")
	waitChild(t, filepath.Join(dir, "refused"))
	c.send(0, "session/cancel", object{"sessionId": c.session})
	r, _ := c.read(6)
	if r["stopReason"] != "cancelled" {
		t.Fatal("等待重试期间未取消", r)
	}
	b, err := os.ReadFile(filepath.Join(dir, "starts"))
	if err != nil || string(b) != "resume\nresume\npartial\nunknown\ncancel\n" {
		t.Fatal("发生重复提交", string(b), err)
	}
	history := c.load(c.session)
	if len(history) != 5 {
		t.Fatal("重试被记录为新回合", len(history))
	}
}

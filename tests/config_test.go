package tests

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (c *client) checkSelection(result object, key, selected string, available ...string) object {
	c.t.Helper()
	options, _ := result["configOptions"].([]any)
	i := slices.IndexFunc(options, func(v any) bool { return v.(object)["id"] == key })
	if i < 0 {
		c.t.Fatal("缺少目标选择器", result)
	}
	opt := options[i].(object)
	if opt["type"] != "select" || opt["currentValue"] != selected || (key == "model" && opt["category"] != "model") {
		c.t.Fatal("当前目标错误", opt)
	}
	for _, v := range append(available, selected) {
		if !slices.ContainsFunc(opt["options"].([]any), func(o any) bool { return o.(object)["value"] == v }) {
			c.t.Fatal("候选值中缺少目标", v)
		}
	}
	return opt
}

func (c *client) newSelected(key, name string) {
	c.t.Helper()
	c.send(8, "session/new", object{"cwd": c.cwd, "mcpServers": []any{}, "configOptions": []object{{"configId": key, "value": name}}})
	r, _ := c.read(8)
	c.checkSelection(r, key, name)
	c.session = r["sessionId"].(string)
	c.commands(r)
}

func (c *client) selectTarget(id int, key, value string) {
	c.send(id, "session/set_config_option", object{"sessionId": c.session, "configId": key, "value": value})
}

func (c *client) checkSavedTarget(path, key, name string) string {
	c.t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var saved, id string
	err = db.QueryRow("SELECT name,native_id FROM session_targets WHERE session_id=?", c.session).Scan(&saved, &id)
	if err != nil || saved != name || id == "" || id == name {
		c.t.Fatalf("目标名称或 ID 不符 %v", err)
	}
	if (key == "project" && uuid.Validate(id) != nil) || (key == "env" && !strings.Contains(id, "asenvcfg_")) {
		c.t.Fatal("未获得预期格式的目标 ID")
	}
	return id
}

func TestSessionSelection(t *testing.T) {
	for _, tc := range []struct{ backend, key, label, name, id string }{
		{"codex", "env", "Codex 云环境", "Development A", "00000000-0000-4000-8000-000000000001~asenvcfg_00000000000000000000000000000001"},
		{"agy", "project", "AGY 远端项目", "example/My Project", "00000000-0000-4000-8000-000000000002"},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			dir := commandFixture(t, tc.backend, `
[ "$1 $2" = "exec --cloud" ]
echo "$*" >> args
[ "$(cat)" = "任务" ]
echo '{"type":"thread.started","thread_id":"session-target-test"}'
echo '{"type":"item.completed","item":{"type":"agent_message","id":"item","text":"完成"}}'
echo '{"type":"turn.completed"}'
`)
			db := filepath.Join(t.TempDir(), "select.sqlite")
			c := start(t, db, dir, tc.backend)
			conn, err := sql.Open("sqlite", db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if _, err = conn.Exec("INSERT INTO targets VALUES (?,?,?),(?,?,?)", tc.backend, tc.name, tc.id, tc.backend, "Other", "other"); err != nil {
				t.Fatal(err)
			}
			c.send(2, "session/options", object{"cwd": dir})
			res, updates := c.read(2)
			if len(updates) != 0 {
				t.Fatal(updates)
			}
			c.checkSelection(res, tc.key, "default", tc.name, "Other")
			c.send(3, "session/list", object{})
			list, _ := c.read(3)
			if len(list["sessions"].([]any)) != 0 {
				t.Fatal("预览创建了会话")
			}
			c.send(4, "session/options", object{"cwd": "."})
			c.failure(4, -32602)
			entry := object{"configId": tc.key, "value": tc.name}
			c.send(5, "session/new", object{"cwd": dir, "mcpServers": []any{}, "configOptions": []object{entry, entry}})
			c.failure(5, -32602)
			c.newSelected(tc.key, tc.name)
			sid := c.session
			c.newSession()
			c.send(6, "session/options", object{"cwd": dir, "sessionId": c.session})
			res, _ = c.read(6)
			c.checkSelection(res, tc.key, "default")
			c.session = sid
			c.selectTarget(9, tc.key, "unknown")
			c.failure(9, -32602)
			c.selectTarget(10, tc.key, "Other")
			res, _ = c.read(10)
			c.checkSelection(res, tc.key, "Other", tc.name)
			c.prompt(11, "/"+tc.key+" "+tc.name)
			heading := fmt.Sprintf("**%s** · \x60%s\x60", tc.label, tc.name)
			updates = c.expect(11, heading)
			if updates[0]["sessionUpdate"] != "config_option_update" {
				t.Fatal(updates)
			}
			c.checkSelection(updates[0], tc.key, tc.name)
			c.prompt(12, "/"+tc.key)
			_, updates = c.read(12)
			c.checkSelection(updates[0], tc.key, tc.name)
			if !strings.Contains(updates[1]["content"].(object)["text"].(string), "/"+tc.key+" "+tc.name) {
				t.Fatal("本地命令未列出目标")
			}
			if _, err = os.Stat(filepath.Join(dir, "args")); !os.IsNotExist(err) {
				t.Fatal("本地命令触发云端任务")
			}
			if c.checkSavedTarget(db, tc.key, tc.name) != tc.id {
				t.Fatal("未保存正确 ID")
			}
			c.send(13, "session/list", object{"cwd": dir})
			res, _ = c.read(13)
			if !slices.ContainsFunc(res["sessions"].([]any), func(o any) bool {
				info := o.(object)
				return info["sessionId"] == sid && info["title"] == tc.label+" · "+tc.name+" · "+sid[:8]
			}) {
				t.Fatal("会话列表缺少目标名称")
			}
			if _, err = conn.Exec("DELETE FROM targets"); err != nil {
				t.Fatal(err)
			}
			c.close()
			d := start(t, db, dir, tc.backend)
			d.session = sid
			d.send(2, "session/load", object{"cwd": dir, "sessionId": sid, "mcpServers": []any{}})
			res, updates = d.read(2)
			d.commands(res)
			d.checkSelection(res, tc.key, tc.name)
			if len(updates) != 4 {
				t.Fatal("命令回放丢失或含临时选项通知", updates)
			}
			if tc.backend != "codex" {
				return
			}
			d.prompt(3, "任务")
			d.selectTarget(4, tc.key, "default")
			d.expect(3, heading+"\n\n完成")
			d.failure(4, -32602)
			d.close()
			e := start(t, db, dir, tc.backend)
			e.session = sid
			e.send(2, "session/load", object{"cwd": dir, "sessionId": sid, "mcpServers": []any{}, "configOptions": []object{{"configId": tc.key, "value": "default"}}})
			res, updates = e.read(2)
			e.commands(res)
			e.checkSelection(res, tc.key, tc.name)
			if len(updates) != 7 || updates[5]["content"].(object)["text"] != heading+"\n\n" {
				t.Fatal("首轮目标未回放")
			}
			e.prompt(3, "任务")
			e.expect(3, "完成")
			data, err := os.ReadFile(filepath.Join(dir, "args"))
			if err != nil || !strings.Contains(string(data), "--env "+tc.id+" -\n") || !strings.Contains(string(data), "resume session-target-test -\n") {
				t.Fatal(err, string(data))
			}
		})
	}
}

func TestCodexEnvironmentPicker(t *testing.T) {
	const id = "00000000-0000-4000-8000-000000000003~asenvcfg_0123456789abcdef0123456789abcdef"
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "test cache"))
	t.Setenv("CODEX_HOME", root)
	t.Setenv("WANT_ID", id)
	dir := commandFixture(t, "codex", `
if [ "$1" = exec ]; then
  [ "$5" = --env ] && [ "$6" = "$WANT_ID" ] || exit 8
  [ "$(cat)" = "verify" ]
  echo '{"type":"thread.started","thread_id":"test-picker"}'
  echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
  echo '{"type":"turn.completed"}'
  exit 0
fi
stty raw -echo
read_bytes() { dd bs=1 count="$1" 2>/dev/null; }
printf 'Cloud - Default  ^x e change'
[ "$(read_bytes 2)" = "$(printf '\030e')" ] || exit 1
frame() {
 printf '\033[2J\033[HCloud environment\r\n%sDefault   Use the default environment\r\n%sEnv Name  Personal environment\r\n' "$1" "$2"
 if [ -f "$CODEX_HOME/duplicate" ]; then printf '  Env Name  Workspace environment\r\n'; fi
 printf 'enter select'
}
frame '› ' '  '
while true; do
 key="$(read_bytes 1)"
 case "$key" in
  "$(printf '\033')") [ "$(read_bytes 2)" = '[B' ] || exit 2
    if [ -z "${picked:-}" ]; then picked=yes;frame '  ' '› ';else picked='';frame '› ' '  ';fi ;;
  "$(printf '\r')") [ "$picked" = yes ] || exit 3
    printf '[tui.default_cloud_environments."other"]\n"other" = "PRIVATE_SENTINEL"\n[tui.default_cloud_environments."%s"]\n"scope" = "%s"\n' "$(pwd -P)" "$WANT_ID" > "$CODEX_HOME/config.toml"
    printf '\033[2J\033[HCloud - Env Name  ^x e change' ;;
  *) exit 0 ;;
 esac
done
`)
	db := filepath.Join(root, "catalog.sqlite")
	refresh := func() ([]byte, error) {
		return exec.Command(os.Getenv("REMOTE_ACP_TEST_BINARY"), "codex", "--db", db, "--refresh").CombinedOutput()
	}
	out, err := refresh()
	if err != nil || string(out) != "Env Name\n" {
		t.Fatal("读取环境失败", err, string(out))
	}
	c := start(t, db, dir, "codex")
	c.newSelected("env", "Env Name")
	c.prompt(3, "verify")
	c.expect(3, "**Codex 云环境** · \x60Env Name\x60\n\nOK")
	if c.checkSavedTarget(db, "env", "Env Name") != id {
		t.Fatal("完整环境 ID 不匹配")
	}
	if err = os.WriteFile(filepath.Join(root, "duplicate"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if out, err = refresh(); err == nil || !strings.Contains(string(out), "同名") {
		t.Fatal("未拒绝重名环境", err, string(out))
	}
	c.newSelected("env", "Env Name")
	if c.checkSavedTarget(db, "env", "Env Name") != id {
		t.Fatal("失败的刷新清除了有效 ID")
	}
}

func TestRemoteProjectPicker(t *testing.T) {
	dir := commandFixture(t, "agy", `
[ "$1" = --remote-agent ] && [ "$2" = --settings ]
[ "$AGY_CLI_OSC7501" = on ]
stty raw -echo
printf 'remote · project\r\n>\r\n'
[ "$(dd bs=1 count=9 2>/dev/null)" = '/projects' ]
printf '> /projects'
[ "$(dd bs=1 count=1 2>/dev/null)" = "$(printf '\r')" ]
printf '\033[2J\033[HType to search projects\r\n> ● CLI Project (Demo)  current\r\n  ○ sample/Remote Workspace\r\n'
[ -z "${DUPLICATE_PROJECT:-}" ] || printf '  ○ sample/Remote Workspace\r\n'
printf 'esc close'
dd bs=1 count=2 >/dev/null 2>&1
`)
	const name = "sample/Remote Workspace"
	db := filepath.Join(dir, "catalog.sqlite")
	c := start(t, db, dir, "agy")
	c.newSession()
	c.prompt(3, "/project")
	_, updates := c.read(3)
	c.checkSelection(updates[0], "project", "default", name, "CLI Project (Demo)")
	c.prompt(4, "/project "+name)
	c.expect(4, "**AGY 远端项目** · \x60"+name+"\x60")
	c.close()
	t.Setenv("DUPLICATE_PROJECT", "yes")
	d := start(t, db, dir, "agy")
	d.newSession()
	d.prompt(3, "/project --refresh")
	d.failure(3, -32603)
	if !strings.Contains(d.out.Text(), "重名") {
		t.Fatal("重复名称未得到明确的错误提示")
	}
	d.send(4, "session/options", object{"cwd": dir})
	r, _ := d.read(4)
	d.checkSelection(r, "project", "default", name)
	d.prompt(5, "/project "+terminalID)
	updates = d.expect(5, "**AGY 远端项目** · \x60"+terminalID+"\x60")
	d.checkSelection(updates[0], "project", terminalID)
	d.prompt(6, "/project default")
	d.expect(6, "**AGY 远端项目** · \x60默认\x60")
}

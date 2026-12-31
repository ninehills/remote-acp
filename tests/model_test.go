package tests

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelSelection(t *testing.T) {
	for _, tc := range []struct {
		backend, key, data string
	}{
		{"codex", "env", `{"models":[{"slug":"first","display_name":"Model A","visibility":"list"},{"slug":"second","display_name":"Model B","visibility":"list"},{"slug":"hidden","visibility":"hide"}]}`},
		{"agy", "project", "first\tModel A\nsecond\tModel B\n"},
	} {
		t.Run(tc.backend, func(t *testing.T) {
			dir := commandFixture(t, tc.backend, "exit 9")
			db := filepath.Join(dir, "db.sqlite")
			file := filepath.Join(dir, "catalog")
			t.Setenv("TEST_CATALOG", file)
			put := func(data string) {
				if err := os.WriteFile(file, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			put(tc.data)
			c := start(t, db, dir, tc.backend)
			store, err := sql.Open("sqlite", db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			if _, err = store.Exec("INSERT INTO targets VALUES(?,?,?)", tc.backend, "alpha", "native"); err != nil {
				t.Fatal(err)
			}
			c.send(2, "session/options", object{"cwd": dir})
			res, _ := c.read(2)
			option := c.checkSelection(res, "model", "default", "first", "second")
			if len(option["options"].([]any)) != 3 {
				t.Fatal("模型列表中存在重复或隐藏项")
			}
			c.send(3, "session/new", object{"cwd": dir, "mcpServers": []any{}, "configOptions": []object{{"configId": "model", "value": "first"}, {"configId": tc.key, "value": "alpha"}}})
			res, _ = c.read(3)
			c.session = res["sessionId"].(string)
			c.commands(res)
			c.checkSelection(res, "model", "first")
			c.checkSelection(res, tc.key, "alpha")
			c.selectTarget(4, "model", "hidden")
			c.failure(4, -32602)
			c.selectTarget(5, "model", "second")
			res, _ = c.read(5)
			c.checkSelection(res, "model", "second")
			c.checkSelection(res, tc.key, "alpha")
			c.prompt(6, "/model Model A")
			u := c.expect(6, "**当前模型** · `first`")
			c.checkSelection(u[0], "model", "first")
			put("malformed")
			c.prompt(7, "/model --refresh")
			c.failure(7, -32603)
			c.prompt(8, "/model")
			_, u = c.read(8)
			c.checkSelection(u[0], "model", "first", "second")
			if !strings.Contains(u[1]["content"].(object)["text"].(string), "/model second") {
				t.Fatal("模型命令未返回可选列表")
			}
			put(strings.ReplaceAll(tc.data, "second", "third"))
			c.prompt(9, "/model --refresh")
			_, u = c.read(9)
			c.checkSelection(u[0], "model", "first", "third")
			c.selectTarget(10, "model", "second")
			c.failure(10, -32602)
			c.close()
			d := start(t, db, dir, tc.backend)
			d.session = c.session
			d.send(2, "session/load", object{"sessionId": d.session, "cwd": dir, "mcpServers": []any{}})
			res, _ = d.read(2)
			d.commands(res)
			d.checkSelection(res, "model", "first", "third")
			d.checkSelection(res, tc.key, "alpha")
			d.selectTarget(3, "model", "third")
			res, _ = d.read(3)
			d.checkSelection(res, "model", "third")
			d.newSession()
			d.send(4, "session/options", object{"cwd": dir, "sessionId": d.session})
			res, _ = d.read(4)
			d.checkSelection(res, "model", "default")
			d.checkSelection(res, tc.key, "default")
			d.close()
			cmd := exec.Command(os.Getenv("REMOTE_ACP_TEST_BINARY"), tc.backend, "--db", db, "--list-models")
			if out, err := cmd.Output(); err != nil || string(out) != "first\tModel A\nthird\tModel B\n" {
				t.Fatalf("模型列表不一致 %q %v", out, err)
			}
		})
	}
}

func TestCodexCloudSavedModel(t *testing.T) {
	dir := commandFixture(t, "codex", `
[ "$1 $2" = "exec --cloud" ]
case "$(cat)" in
  first) [ "$5 $6 $7 $8 $9" = "--model fast --env fixed -" ] ;;
  second) [ "$5 $6 $7" = "resume saved-thread -" ] && [ "$#" = 7 ] ;;
  *) exit 11 ;;
esac
echo '{"type":"thread.started","thread_id":"saved-thread"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	data := `{"models":[{"slug":"fast","visibility":"list"},{"slug":"deep","visibility":"list"}]}`
	file := filepath.Join(dir, "models.json")
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CATALOG", file)
	db := filepath.Join(dir, "fixed.sqlite")
	c := start(t, db, dir, "codex", "--env", "fixed")
	c.newSelected("model", "fast")
	c.prompt(3, "first")
	c.selectTarget(4, "model", "deep")
	c.expect(3, "OK")
	c.failure(4, -32602)
	c.close()
	d := start(t, db, dir, "codex", "--env", "fixed")
	d.session = c.session
	d.send(2, "session/load", object{"sessionId": d.session, "cwd": dir, "mcpServers": []any{}, "configOptions": []object{{"configId": "model", "value": "deep"}}})
	res, _ := d.read(2)
	d.commands(res)
	d.checkSelection(res, "model", "fast")
	d.selectTarget(3, "model", "fast")
	res, _ = d.read(3)
	d.checkSelection(res, "model", "fast")
	d.prompt(4, "/model deep")
	d.expect(4, "Codex Cloud 续聊沿用线程的模型，请新建会话切换模型。")
	d.prompt(5, "second")
	d.expect(5, "OK")
}

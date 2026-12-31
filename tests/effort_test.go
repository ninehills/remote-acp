package tests

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func (c *client) checkLevels(r object, current string, levels ...string) {
	c.t.Helper()
	if current == "" {
		for _, item := range r["configOptions"].([]any) {
			if item.(object)["id"] == "effort" {
				c.t.Fatal("模型没有可选等级", item)
			}
		}
		return
	}
	option := c.checkSelection(r, "effort", current)
	var values []string
	for _, v := range option["options"].([]any) {
		values = append(values, v.(object)["value"].(string))
	}
	if option["category"] != "thought_level" || option["name"] != "思考等级" || !slices.Equal(values, levels) {
		c.t.Fatal("思考等级与模型不匹配", option)
	}
}

func TestCodexEffort(t *testing.T) {
	dir := commandFixture(t, "codex", `
case "$(cat)" in
  first) [ "$*" = "exec --cloud --json --skip-git-repo-check --effort low --model fast --env fixed -" ] ;;
  second) [ "$*" = "exec --cloud --json --skip-git-repo-check --effort high resume saved-thread -" ] ;;
  *) exit 11 ;;
esac
echo '{"type":"thread.started","thread_id":"saved-thread"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	file := filepath.Join(dir, "models")
	data := `{"models":[
		{"slug":"fast","visibility":"list","default_reasoning_level":"medium","supported_reasoning_levels":[{"effort":"low"},{"effort":"medium"},{"effort":"high"},{"effort":"persistent"}]},
		{"slug":"small","visibility":"list","default_reasoning_level":"low","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}]}
	]}`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CATALOG", file)
	db := filepath.Join(dir, "db.sqlite")
	c := start(t, db, dir, "codex", "--env", "fixed")
	c.send(2, "session/new", object{"cwd": dir, "mcpServers": []any{}, "configOptions": []object{{"configId": "effort", "value": "low"}, {"configId": "model", "value": "fast"}}})
	r, _ := c.read(2)
	c.session = r["sessionId"].(string)
	c.commands(r)
	c.checkLevels(r, "low", "low", "medium", "high", "persistent")
	c.selectTarget(3, "model", "small")
	r, _ = c.read(3)
	c.checkLevels(r, "low", "low", "high")
	c.selectTarget(4, "effort", "persistent")
	c.failure(4, -32602)
	c.selectTarget(5, "model", "fast")
	r, _ = c.read(5)
	c.checkLevels(r, "medium", "low", "medium", "high", "persistent")
	c.prompt(6, "/effort low")
	u := c.expect(6, "**思考等级** · `low`")
	c.checkLevels(u[0], "low", "low", "medium", "high", "persistent")
	c.prompt(7, "first")
	c.expect(7, "OK")
	c.close()

	d := start(t, db, dir, "codex", "--env", "fixed")
	d.session = c.session
	d.send(2, "session/load", object{"sessionId": d.session, "cwd": dir, "mcpServers": []any{}})
	r, _ = d.read(2)
	d.commands(r)
	d.checkSelection(r, "model", "fast")
	d.checkLevels(r, "low", "low", "medium", "high", "persistent")
	d.selectTarget(3, "effort", "high")
	r, _ = d.read(3)
	d.checkLevels(r, "high", "low", "medium", "high", "persistent")
	d.prompt(4, "second")
	d.expect(4, "OK")
}

func TestAGYEffort(t *testing.T) {
	dir := commandFixture(t, "agy", "exit 9")
	file := filepath.Join(dir, "models")
	data := `neon-high	Gemini Neon (High)
neon-xhigh	Gemini Neon (XHigh)
neon-medium	Gemini Neon (Medium)
neon-low	Gemini Neon (Low)
carbon-high	Gemini Carbon (High)
carbon-medium	Gemini Carbon (Medium)
carbon-low	Gemini Carbon (Low)
orchestrator-neon	Orchestrator (Neon)
orchestrator	Orchestrator (Carbon)
single-high	Single (High)
`
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_CATALOG", file)
	path := filepath.Join(dir, "db.sqlite")
	c := start(t, path, dir, "agy")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec(`INSERT INTO model_catalog VALUES ('agy','[{"ID":"neon-high","Name":"Gemini Neon (High)"}]',unixepoch())`); err != nil {
		t.Fatal(err)
	}
	c.send(2, "session/new", object{"cwd": dir, "mcpServers": []any{}, "configOptions": []object{{"configId": "model", "value": "neon-xhigh"}}})
	r, _ := c.read(2)
	c.session = r["sessionId"].(string)
	c.commands(r)
	models := c.checkSelection(r, "model", "neon", "carbon", "default", "orchestrator", "orchestrator-neon", "single-high")
	if len(models["options"].([]any)) != 6 || models["options"].([]any)[1].(object)["name"] != "Gemini Neon" {
		t.Fatal("模型未正确合并", models)
	}
	c.checkLevels(r, "xhigh", "low", "medium", "high", "xhigh")
	c.selectTarget(3, "model", "carbon")
	r, _ = c.read(3)
	c.checkLevels(r, "medium", "low", "medium", "high")
	c.selectTarget(4, "effort", "xhigh")
	c.failure(4, -32602)
	c.selectTarget(5, "model", "orchestrator-neon")
	r, _ = c.read(5)
	c.checkLevels(r, "")
	c.selectTarget(6, "effort", "low")
	c.failure(6, -32602)
	c.prompt(7, "/model neon-high")
	u := c.expect(7, "**当前模型** · `neon` · **思考等级** · `high`")
	c.checkLevels(u[0], "high", "low", "medium", "high", "xhigh")
	c.selectTarget(8, "effort", "low")
	r, _ = c.read(8)
	c.checkLevels(r, "low", "low", "medium", "high", "xhigh")
	c.close()
	var stored string
	if err = db.QueryRow("SELECT model FROM session_models WHERE session_id=?", c.session).Scan(&stored); err != nil || stored != "neon-low" {
		t.Fatal("未保存官方完整模型 ID", stored, err)
	}

	d := start(t, path, dir, "agy")
	d.session = c.session
	d.send(2, "session/load", object{"sessionId": d.session, "cwd": dir, "mcpServers": []any{}, "configOptions": []object{{"configId": "model", "value": "neon"}, {"configId": "effort", "value": "expired"}}})
	r, _ = d.read(2)
	d.commands(r)
	d.checkSelection(r, "model", "neon")
	d.checkLevels(r, "low", "low", "medium", "high", "xhigh")
	d.selectTarget(3, "model", "default")
	r, _ = d.read(3)
	d.checkLevels(r, "")
}

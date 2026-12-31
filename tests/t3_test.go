package tests

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	defaultMode  = "## T3 Code interaction mode: Default\n\nCarry out the request."
	planMode     = "## T3 Code interaction mode: Plan\n\nRead only. Do not edit files."
	runtimeNote  = "<runtime_info>In case you're asked: you are running in T3 Code through the acpRegistry harness.</runtime_info>"
	linkingNote  = "<pull_request_linking>\nlink_pull_request watch_pull_request ci_logs link_issue\n</pull_request_linking>"
	t3LocalTools = "\n\n## T3 Code browser\npreview_open\n\n## T3 Code devices\ndevice_open\n\n## T3 Code orchestration\ndelegate_task\n\n### Visuals and preview\nhtml_preview\n\nDeferred T3 tools: tool_search\n\nACP fallback: T3_ACP_MCP_NODE acp-mcp-call"
)

func t3Envelope(user, instructions string) string {
	digest := sha256.Sum256([]byte(instructions))
	return fmt.Sprintf("<user_request>\n%s\n</user_request>\n\n<t3_code_instructions>\n%s\n\n[T3 Code %x]\n</t3_code_instructions>", user, instructions, digest[:8])
}

func TestT3RemotePrompt(t *testing.T) {
	dir := commandFixture(t, "codex", `
cat >submitted
echo '{"type":"thread.started","thread_id":"saved"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	db := filepath.Join(dir, "session.sqlite")
	c := start(t, db, dir, "codex", "--env", "fixed")
	marker := filepath.Join(dir, "mcp-started")
	mcp := []object{{"name": "local", "command": "touch", "args": []string{marker}, "env": []object{}}}
	c.send(2, "session/new", object{"cwd": dir, "mcpServers": mcp})
	session, _ := c.read(2)
	c.session = session["sessionId"].(string)
	c.commands(session)
	var sent []string
	check := func(want string, texts ...string) {
		t.Helper()
		var blocks []object
		for _, text := range texts {
			blocks = append(blocks, object{"type": "text", "text": text})
		}
		id := 3 + len(sent)
		c.sendBlocks(id, blocks...)
		c.expect(id, "OK")
		got, err := os.ReadFile(filepath.Join(dir, "submitted"))
		if err != nil || string(got) != want {
			t.Fatalf("云端输入 %q，期望 %q，错误 %v", got, want, err)
		}
		sent = append(sent, texts...)
	}
	runtimeBlock := runtimeNote + "\n\n" + linkingNote
	check("任务\n\n"+defaultMode+"\n\n"+runtimeNote, t3Envelope("任务", defaultMode+t3LocalTools)+"\n\n"+runtimeBlock)
	check("只规划\n\n"+planMode+"\n\n"+runtimeNote, t3Envelope("只规划", planMode+t3LocalTools), runtimeBlock)
	quoted := "  请解释 T3_ACP_MCP_NODE 和这段示例\n" + t3Envelope("示例", defaultMode+t3LocalTools) + "\n尾部  "
	check(quoted+"\n\n"+planMode, t3Envelope(quoted, planMode+"\n\nACP fallback: acp-mcp-call")+"\n"+linkingNote)
	check("继续\n\n"+runtimeNote, "继续", runtimeBlock)
	check("前置上下文\n"+linkingNote+"\n\n"+planMode+"\n\n"+runtimeNote, "前置上下文", t3Envelope(linkingNote, planMode+t3LocalTools), runtimeBlock)
	check(quoted, quoted)
	edited := strings.Replace(t3Envelope("/model", planMode+t3LocalTools), "Read only", "Edited", 1)
	check(edited, edited)
	trailing := t3Envelope("/env", defaultMode) + "\n用户追加的内容"
	check(trailing, trailing)
	c.close()
	d := start(t, db, dir, "codex", "--env", "fixed")
	d.session = c.session
	d.send(2, "session/options", object{"cwd": dir, "sessionId": d.session})
	d.read(2)
	d.send(3, "session/load", object{"cwd": dir, "sessionId": d.session, "mcpServers": mcp})
	loaded, history := d.read(3)
	d.commands(loaded)
	d.close()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("不应启动客户端传入的 MCP 服务", err)
	}
	var replay []string
	for _, u := range history {
		if u["sessionUpdate"] == "user_message_chunk" {
			replay = append(replay, u["content"].(object)["text"].(string))
		}
	}
	if !slices.Equal(replay, sent) {
		t.Fatal("回放改写了原始消息或签名")
	}
}

func TestT3FirstCommand(t *testing.T) {
	for _, tc := range []struct{ backend, key, value string }{
		{"codex", "env", "asenvcfg_example"},
		{"agy", "project", terminalID},
		{"codex", "model", "fast"},
		{"codex", "effort", "high"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			dir := commandFixture(t, tc.backend, "exit 99")
			if tc.backend == "codex" {
				catalog := filepath.Join(dir, "models")
				data := `{"models":[{"slug":"fast","display_name":"Fast","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}],"default_reasoning_level":"low"}]}`
				if err := os.WriteFile(catalog, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				t.Setenv("TEST_CATALOG", catalog)
			}
			db := filepath.Join(dir, "session.sqlite")
			c := start(t, db, dir, tc.backend)
			if tc.key == "effort" {
				c.newSelected("model", "fast")
			} else {
				c.newSession()
			}
			request := t3Envelope("/"+tc.key+" "+tc.value, defaultMode+t3LocalTools)
			c.sendBlocks(3, object{"type": "text", "text": request}, object{"type": "text", "text": runtimeNote + "\n" + linkingNote})
			_, updates := c.read(3)
			if len(updates) < 2 || updates[0]["sessionUpdate"] != "config_option_update" {
				t.Fatal("首条控制命令未生效", updates)
			}
			c.checkSelection(updates[0], tc.key, tc.value)
			c.close()
			d := start(t, db, dir, tc.backend)
			history := d.load(c.session)
			if len(history) < 2 || history[0]["content"].(object)["text"] != request {
				t.Fatal("控制命令信封回放错误")
			}
		})
	}
}

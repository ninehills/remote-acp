package tests

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

func TestRuntimeSelection(t *testing.T) {
	backend, name := os.Getenv("REMOTE_ACP_LIVE"), os.Getenv("REMOTE_ACP_TEST_TARGET")
	if backend == "" || name == "" {
		t.Skip("设置 REMOTE_ACP_LIVE 和 REMOTE_ACP_TEST_TARGET，验证真实的会话选项")
	}
	key, label := "env", "Codex 云环境"
	prefix := "REMOTE_ACP_TEST_" + strings.ToUpper(backend) + "_"
	model, effort := os.Getenv(prefix+"MODEL"), os.Getenv(prefix+"EFFORT")
	next, nextEffort := model, os.Getenv(prefix+"NEXT_EFFORT")
	if nextEffort == "" {
		nextEffort = effort
	}
	if backend == "agy" {
		key, label = "project", "AGY 远端项目"
		next = os.Getenv(prefix + "NEXT_MODEL")
		if next == "" {
			next = model
		}
	}
	cwd := os.Getenv("REMOTE_ACP_TEST_CWD")
	if cwd == "" {
		cwd = t.TempDir()
	}
	db := filepath.Join(t.TempDir(), "runtime.sqlite")
	cmd := exec.Command(os.Getenv("REMOTE_ACP_TEST_BINARY"), backend, "--db", db, "--refresh")
	out, err := cmd.Output()
	if err != nil || !slices.Contains(strings.Split(string(out), "\n"), name) {
		t.Fatalf("官方 CLI 未列出所选名称 %v", err)
	}
	c := start(t, db, cwd, backend)
	c.send(2, "session/options", object{"cwd": cwd})
	r, u := c.read(2)
	if len(u) > 0 {
		t.Fatal("预览时发送了更新")
	}
	c.checkSelection(r, key, "default", name)
	if model != "" {
		c.checkSelection(r, "model", "default", model, next)
	}
	if backend == "codex" {
		c.newSelected(key, name)
	} else {
		c.newSession()
		c.selectTarget(3, key, name)
		r, _ = c.read(3)
		c.checkSelection(r, key, name)
	}
	if model != "" {
		c.selectTarget(7, "model", model)
		r, _ = c.read(7)
		c.checkSelection(r, "model", model)
		c.checkSelection(r, key, name)
	}
	if effort != "" {
		c.selectTarget(8, "effort", effort)
		r, _ = c.read(8)
		c.checkSelection(r, "effort", effort)
		c.checkSelection(r, "model", model)
		c.checkSelection(r, key, name)
	}
	token := "RUN_" + uuid.NewString()[:8]
	c.prompt(4, "只输出以下随机标记，不加任何其他文字、格式或标点，禁止使用工具。"+token)
	first := c.expect(4, fmt.Sprintf("**%s** · \x60%s\x60\n\n%s", label, name, token))
	native := c.checkSavedTarget(db, key, name)
	thread := remote(t, db, c.session)
	checkLiveSelection(t, backend, first, thread, model, effort)
	c.close()
	d := start(t, db, cwd, backend)
	d.session = c.session
	d.send(2, "session/load", object{"cwd": cwd, "sessionId": d.session, "mcpServers": []any{}, "configOptions": []object{{"configId": key, "value": "default"}}})
	r, u = d.read(2)
	d.commands(r)
	d.checkSelection(r, key, name)
	if model != "" {
		d.checkSelection(r, "model", model)
		if effort != "" {
			d.checkSelection(r, "effort", effort)
		}
		if backend == "codex" {
			d.selectTarget(9, "model", "default")
			d.failure(9, -32602)
		}
		d.selectTarget(10, "model", next)
		r, _ = d.read(10)
		d.checkSelection(r, "model", next)
		d.checkSelection(r, key, name)
	}
	if nextEffort != "" {
		d.selectTarget(11, "effort", nextEffort)
		r, _ = d.read(11)
		d.checkSelection(r, "effort", nextEffort)
		d.checkSelection(r, "model", next)
		d.checkSelection(r, key, name)
	}
	if len(u) != len(first)+1 || !reflect.DeepEqual(u[1:], first) {
		t.Fatal("重启后回放与原始会话不一致")
	}
	d.selectTarget(3, key, "default")
	d.failure(3, -32602)
	d.prompt(4, "只输出上一次对话里的随机标记，不加任何标点、格式或其他文字，禁止使用工具。")
	second := d.expect(4, token)
	if backend == "agy" {
		requireNative(t, second)
	}
	checkLiveSelection(t, backend, second, thread, next, nextEffort)
	if thread != remote(t, db, d.session) || native != d.checkSavedTarget(db, key, name) {
		t.Fatal("重启后云端目标或会话 ID 有变化")
	}
	t.Logf("%s %s，已解析 ID，回放、绑定保护及重启续聊通过", label, name)
}

func requireNative(t *testing.T, updates []object) {
	t.Helper()
	for _, u := range updates {
		meta, _ := u["_meta"].(object)
		status, _ := meta["remote-acp/agy"].(object)
		if u["sessionUpdate"] == "agent_message_chunk" && status["transport"] == "acp" {
			return
		}
	}
	t.Fatal("未收到 agy acp 原生续聊文本")
}

func checkLiveSelection(t *testing.T, backend string, updates []object, thread, model, effort string) {
	t.Helper()
	if backend == "codex" {
		if effort != "" {
			checkCodexStatus(t, thread, model, effort)
		}
		return
	}
	if model == "" {
		return
	}
	if effort != "" {
		model += "-" + effort
	}
	for _, update := range updates {
		if update["sessionUpdate"] != "usage_update" {
			continue
		}
		meta, _ := update["_meta"].(object)
		status, _ := meta["remote-acp/agy"].(object)
		if status["model"] == model {
			t.Logf("AGY 回合确认 %s", model)
			return
		}
	}
	t.Fatalf("未收到 %s 对应的用量事件", model)
}

func TestCloud(t *testing.T) {
	backend := os.Getenv("REMOTE_ACP_LIVE")
	if backend == "" {
		t.Skip("设置 REMOTE_ACP_LIVE=codex 或 agy，运行真实云端测试")
	}
	args := []string{backend}
	if backend == "agy" {
		args = append(args, "--project", os.Getenv("REMOTE_ACP_PROJECT"))
	} else {
		args = append(args, "--env", os.Getenv("REMOTE_ACP_ENV"))
	}
	cwd := os.Getenv("REMOTE_ACP_TEST_CWD")
	if cwd == "" {
		cwd = t.TempDir()
	}
	db := filepath.Join(t.TempDir(), "e2e.sqlite")
	token := "ACP_" + uuid.NewString()[:8]
	runArgs := args
	if id := os.Getenv("REMOTE_ACP_TEST_CONVERSATION"); backend == "agy" && id != "" {
		runArgs = append(runArgs, "--conversation", id)
		t.Log("复用指定的 AGY 远端测试会话")
	}
	c := start(t, db, cwd, runArgs...)
	c.newSession()
	p1 := fmt.Sprintf("只回复这个随机测试标记 %s，不加标点，勿用工具或读写任何文件。", token)
	p2 := "只复述上一轮的随机测试标记，勿用工具，不加任何解释或符号。"
	c.prompt(3, p1)
	c.prompt(4, p2)
	first := c.expect(3, token)
	id := remote(t, db, c.session)
	second := c.expect(4, token)
	if backend == "agy" {
		requireNative(t, second)
	}
	c.close()
	d := start(t, db, cwd, runArgs...)
	history := d.load(c.session)
	if len(history) != len(first)+len(second)+2 {
		t.Fatal("回放事件数错误", len(history))
	}
	for i, prompt := range map[int]string{0: p1, 1 + len(first): p2} {
		if history[i]["sessionUpdate"] != "user_message_chunk" || history[i]["content"].(object)["text"] != prompt {
			t.Fatal("回放的用户消息不匹配")
		}
	}
	i := 0
	for _, u := range history {
		if u["sessionUpdate"] == "user_message_chunk" {
			continue
		}
		original, _ := json.Marshal(append(first, second...)[i])
		replayed, _ := json.Marshal(u)
		if !bytes.Equal(original, replayed) {
			t.Fatalf("回放事件 %d 不一致", i)
		}
		i++
	}
	d.prompt(3, "只回复前两轮中刚才重复过的随机测试标记。不要使用工具、标点或代码围栏。")
	d.expect(3, token)
	if id != remote(t, db, d.session) {
		t.Fatal("重启后 ID 变化")
	}
	t.Logf("重启前后远端 ID 相同，回放 %d 条", len(history))
	flag := "--thread"
	if backend == "agy" {
		flag = "--conversation"
	}
	importDB := filepath.Join(t.TempDir(), "import.sqlite")
	imported := start(t, importDB, cwd, append(args, flag, id)...)
	imported.newSession()
	if len(imported.load(imported.session)) != 0 {
		t.Fatal("意外导入了云端历史")
	}
	imported.prompt(7, "只回复上一条回答中的随机测试标记。勿用工具或添加其他内容。")
	imported.expect(7, token)
	if len(imported.load(imported.session)) < 2 || remote(t, importDB, imported.session) != id {
		t.Fatal("按 ID 续聊失败")
	}
	imported.close()
	t.Log("通过云端 ID 新建本地会话，续聊及本地回放成功")
	if backend == "agy" {
		var question, answer string
		asked := false
		d.choose = func(p object) string {
			if p["toolCall"].(object)["title"] == "Trust this folder? "+d.cwd {
				return "once"
			}
			for _, v := range p["options"].([]any) {
				o := v.(object)
				if strings.Contains(o["name"].(string), "橙色") {
					asked = true
					question = p["toolCall"].(object)["title"].(string)
					answer = o["name"].(string)
					return o["optionId"].(string)
				}
			}
			t.Fatalf("未找到预期的问答选项 %v", p["options"])
			return ""
		}
		d.prompt(4, "请必须使用内置的 ask_question 向用户提问工具，显示一个单选题，请我选择青色或橙色。等我选了以后只回复所选颜色。不要读写文件或执行命令。")
		requireNative(t, d.expect(4, "橙色"))
		if !asked {
			t.Fatal("未收到交互式提问")
		}
		replayer := start(t, db, cwd, args...)
		replayed := replayer.load(c.session)
		replayer.close()
		found, usage := false, false
		for i, v := range replayed {
			if v["sessionUpdate"] == "usage_update" && v["size"].(float64) > 0 && v["_meta"] != nil {
				usage = true
			}
			if i > 0 && v["sessionUpdate"] == "user_message_chunk" && v["content"].(object)["text"] == answer && replayed[i-1]["sessionUpdate"] == "agent_message_chunk" && replayed[i-1]["content"].(object)["text"] == question {
				found = true
			}
		}
		if !found || !usage {
			t.Fatalf("回放问答 %t，实际用量 %t", found, usage)
		}
		t.Log("问答与用量回放一致，无重复审批")
	}
	d.prompt(5, "请用中文编写一篇三千字的关于降雨的文章，不使用任何工具。")
	time.Sleep(1500 * time.Millisecond)
	d.send(0, "session/cancel", object{"sessionId": d.session})
	r, _ := d.read(5)
	if r["stopReason"] != "cancelled" {
		t.Fatal("取消未生效", r)
	}
	d.send(6, "session/list", object{"cwd": cwd})
	r, u := d.read(6)
	if len(u) != 0 || len(r["sessions"].([]any)) != 1 {
		t.Fatal("会话列表错误或取消后仍有更新", r)
	}
}

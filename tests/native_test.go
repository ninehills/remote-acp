package tests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runNativeCLI() {
	time.AfterFunc(15*time.Second, func() { os.Exit(9) })
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	send := func(m object) {
		m["jsonrpc"] = "2.0"
		if out.Encode(m) != nil {
			os.Exit(8)
		}
	}
	var sid string
	update := func(id, kind, text string, tag bool) {
		u := object{"sessionUpdate": kind, "content": object{"type": "text", "text": text}}
		if tag {
			u["messageId"] = "step-1"
		}
		send(object{"method": "session/update", "params": object{"sessionId": id, "update": u}})
	}
	var pending any
	for {
		var m object
		if in.Decode(&m) != nil {
			return
		}
		params, _ := m["params"].(object)
		id := m["id"]
		reply := func(r object) { send(object{"id": id, "result": r}) }
		switch m["method"] {
		case "initialize":
			if _, err := os.Stat("no-native"); err == nil {
				return
			}
			reply(object{"protocolVersion": 1, "agentCapabilities": object{"loadSession": true, "promptCapabilities": object{"image": true}}})
		case "session/load":
			sid = params["sessionId"].(string)
			if sid == "" || len(params["mcpServers"].([]any)) != 0 {
				os.Exit(7)
			}
			update(sid, "user_message_chunk", "HISTORY", false)
			update(sid, "agent_message_chunk", "HISTORY", true)
			reply(object{})
		case "session/cancel":
			if pending == nil || params["sessionId"] != sid {
				os.Exit(3)
			}
			_ = os.WriteFile("cancelled", []byte(sid), 0600)
			id = pending
			reply(object{"stopReason": "cancelled"})
			return
		case "session/prompt":
			if sid == "" || sid != params["sessionId"] {
				os.Exit(6)
			}
			prompt := params["prompt"].([]any)[0].(object)["text"].(string)
			response := "OK"
			tag := true
			switch prompt {
			case "pid":
				response = fmt.Sprintf("%d %s", os.Getpid(), sid)
			case "permission":
				send(object{"method": "session/request_permission", "id": "approval", "params": object{
					"sessionId": sid,
					"toolCall":  object{"title": "Run date", "toolCallId": "native-tool", "kind": "execute", "rawInput": object{"cmd": "date"}},
					"options": []object{
						{"kind": "allow_once", "optionId": "yes", "name": "Allow"},
						{"kind": "reject_once", "optionId": "no", "name": "Reject"},
					},
				}})
				var choice object
				if in.Decode(&choice) != nil || choice["id"] != "approval" {
					os.Exit(5)
				}
				response = choice["result"].(object)["outcome"].(object)["optionId"].(string)
			case "markdown", "question":
				tag = prompt == "markdown"
				response = "\n请选择\n- [1] 青色\n- [2] 橙色\n"
			case "2":
				response = "ORANGE"
			case "bullets":
				response = "• 原样保留\n\n- 第二项"
			case "disconnect":
				fmt.Fprintln(os.Stderr, "PRIVATE_SENTINEL")
				return
			case "refusal":
				reply(object{"stopReason": "refusal"})
				continue
			case "cancel", cancelPrompt:
				pending = id
				update(sid, "agent_message_chunk", "working", true)
				continue
			}
			update("unrelated", "agent_message_chunk", "CROSSTALK", true)
			update(sid, "agent_message_chunk", response, tag)
			reply(object{"stopReason": "end_turn"})
		default:
			os.Exit(4)
		}
	}
}

func TestAGYNativeVerification(t *testing.T) {
	dir := terminalFixture(t, "tck")
	db := filepath.Join(dir, "import.sqlite")
	c := start(t, db, dir, "agy", "--conversation", terminalID)
	c.newSession()
	c.prompt(3, "pid")
	c.expect(3, "OK")
	c.prompt(4, "bullets")
	requireNative(t, c.expect(4, "• 原样保留\n\n- 第二项"))
	c.close()
	d := start(t, db, t.TempDir(), "agy")
	d.load(c.session)
	d.prompt(3, "pid")
	d.expect(3, "OK")
	d.prompt(4, "bullets")
	requireNative(t, d.expect(4, "• 原样保留\n\n- 第二项"))
}

func TestAGYNativeConversation(t *testing.T) {
	dir := terminalFixture(t, "tck")
	db := filepath.Join(dir, "native.sqlite")
	c := start(t, db, dir, "agy")
	c.newSession()
	c.prompt(3, "first")
	c.expect(3, "OK")
	sid := remote(t, db, c.session)
	c.prompt(4, "pid")
	_, updates := c.read(4)
	if len(updates) != 1 {
		t.Fatal("原生历史或其他会话泄漏", updates)
	}
	identity := updates[0]["content"].(object)["text"].(string)
	if !strings.HasSuffix(identity, " "+sid) {
		t.Fatal("原生 AGY 没有加载 PTY 会话", identity)
	}
	c.prompt(5, "pid")
	c.expect(5, identity)
	var requests int
	c.choose = func(p object) string {
		requests++
		tool := p["toolCall"].(object)
		switch tool["title"] {
		case "Run date":
			if tool["toolCallId"] != "native-tool" || tool["rawInput"].(object)["cmd"] != "date" {
				t.Fatal("审批上下文丢失", tool)
			}
			return "no"
		case "请选择":
			return "2"
		default:
			t.Fatal("意外审批", p)
			return ""
		}
	}
	c.prompt(6, "permission")
	c.expect(6, "no")
	c.prompt(7, "question")
	c.expect(7, "ORANGE")
	c.prompt(8, "markdown")
	c.expect(8, "请选择\n- [1] 青色\n- [2] 橙色")
	c.prompt(9, "bullets")
	c.expect(9, "• 原样保留\n\n- 第二项")
	if requests != 2 {
		t.Fatal("审批次数异常", requests)
	}
	c.prompt(10, "refusal")
	if result, _ := c.read(10); result["stopReason"] != "refusal" {
		t.Fatal(result)
	}
	c.close()
	d := start(t, db, dir, "agy")
	replay := d.load(c.session)
	var answers int
	for _, u := range replay {
		content, _ := u["content"].(object)
		if content["text"] == "橙色" {
			answers++
		}
		if content["text"] == "HISTORY" || content["text"] == "CROSSTALK" {
			t.Fatal("导入了额外消息", content)
		}
	}
	if answers != 1 {
		t.Fatal("选择没有准确回放", answers)
	}
	d.prompt(3, "bullets")
	d.expect(3, "• 原样保留\n\n- 第二项")
	d.prompt(4, "disconnect")
	d.failure(4, -32603)
	d.onUpdate = func(u object) {
		if u["sessionUpdate"] == "agent_message_chunk" {
			d.send(0, "session/cancel", object{"sessionId": d.session})
		}
	}
	d.prompt(5, "cancel")
	if r, _ := d.read(5); r["stopReason"] != "cancelled" {
		t.Fatal(r)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cancelled")); err != nil || string(b) != sid {
		t.Fatal("取消通知没有送达原生会话", err)
	}
	d.onUpdate = nil
	if err := os.WriteFile(filepath.Join(dir, "no-native"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	d.prompt(6, "pid")
	d.expect(6, "OK")
	if remote(t, db, d.session) != sid {
		t.Fatal("回退后会话 ID 变化")
	}
}

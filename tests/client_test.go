package tests

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

type object = map[string]any

type client struct {
	t            *testing.T
	cmd          *exec.Cmd
	in           io.WriteCloser
	reader       io.ReadCloser
	out          *bufio.Scanner
	log          bytes.Buffer
	session, cwd string
	choose       func(object) string
	onUpdate     func(object)
}

func start(t *testing.T, db, cwd string, args ...string) *client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	t.Cleanup(cancel)
	binary := os.Getenv("REMOTE_ACP_TEST_BINARY")
	var err error
	c := &client{t: t, cwd: cwd, cmd: exec.CommandContext(ctx, binary, append(args, "--db", db)...)}
	c.cmd.Stderr = &c.log
	c.in, err = c.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.reader = r
	c.out = bufio.NewScanner(r)
	c.out.Buffer(nil, 16<<20)
	if err = c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	c.send(1, "initialize", object{"protocolVersion": 1, "clientCapabilities": object{}})
	resp, _ := c.read(1)
	info, _ := resp["agentInfo"].(object)
	prompts, _ := resp["agentCapabilities"].(object)["promptCapabilities"].(object)
	if prompts["image"] != true || prompts["embeddedContext"] != true || prompts["audio"] == true {
		t.Fatalf("附件能力声明错误 %v", prompts)
	}
	if info["name"] != "remote-acp" || info["version"] == "" || resp["protocolVersion"] != float64(1) || resp["agentCapabilities"].(object)["loadSession"] != true {
		t.Fatal(resp)
	}
	return c
}

func (c *client) close() {
	if c.in == nil {
		return
	}
	if err := c.in.Close(); err != nil {
		c.t.Error(err)
	}
	c.in = nil
	if err := c.cmd.Wait(); err != nil || c.log.Len() > 0 {
		c.t.Errorf("退出 %v, stderr %s", err, c.log.String())
	}
}

func (c *client) write(m object) {
	m["jsonrpc"] = "2.0"
	if err := json.NewEncoder(c.in).Encode(m); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) send(id int, method string, params object) {
	m := object{"method": method, "params": params}
	if id != 0 {
		m["id"] = id
	}
	c.write(m)
}

func (c *client) read(id int) (object, []object) {
	c.t.Helper()
	var updates []object
	for c.out.Scan() {
		var m object
		if err := json.Unmarshal(c.out.Bytes(), &m); err != nil || m["jsonrpc"] != "2.0" {
			c.t.Fatalf("无效的 ACP 输出 %q", c.out.Text())
		}
		if m["method"] == nil {
			if m["id"] != float64(id) || m["error"] != nil {
				c.t.Fatalf("请求 %d 的响应 %v", id, m)
			}
			return m["result"].(object), updates
		}
		params := m["params"].(object)
		if params["sessionId"] != c.session {
			c.t.Fatal("会话不匹配", params["sessionId"])
		}
		switch m["method"] {
		case "session/update":
			updates = append(updates, params["update"].(object))
			if c.onUpdate != nil {
				c.onUpdate(updates[len(updates)-1])
			}
		case "session/request_permission":
			if args, ok := params["toolCall"].(object); ok && args["title"] == "Trust this folder? "+c.cwd && c.choose == nil {
				c.write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": "once"}}})
				continue
			}
			if c.choose == nil {
				c.t.Fatalf("未预期的权限请求 %v", params)
			}
			opt := c.choose(params)
			c.write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": opt}}})
		default:
			c.t.Fatal("未预期的请求", m["method"])
		}
	}
	c.t.Fatalf("等待 %d 时连接关闭 %v", id, c.out.Err())
	return nil, nil
}

func (c *client) newSession() {
	c.send(2, "session/new", object{"cwd": c.cwd, "mcpServers": []any{}})
	r, _ := c.read(2)
	c.session = r["sessionId"].(string)
	c.commands(r)
}

func (c *client) commands(r object) {
	c.t.Helper()
	if r["configOptions"] == nil {
		return
	}
	var frame object
	if !c.out.Scan() || json.Unmarshal(c.out.Bytes(), &frame) != nil || frame["method"] != "session/update" {
		c.t.Fatal("缺少会话命令")
	}
	p := frame["params"].(object)
	u := p["update"].(object)
	commands, _ := u["availableCommands"].([]any)
	if p["sessionId"] != c.session || u["sessionUpdate"] != "available_commands_update" || !slices.ContainsFunc(commands, func(x any) bool { return x.(object)["name"] == "model" }) {
		c.t.Fatal("会话命令通知错误", u)
	}
	for _, opt := range r["configOptions"].([]any) {
		if !slices.ContainsFunc(commands, func(x any) bool { return x.(object)["name"] == opt.(object)["id"] }) {
			c.t.Fatal("缺少配置项命令", opt)
		}
	}
}

func (c *client) prompt(id int, text string) {
	c.send(id, "session/prompt", object{"sessionId": c.session, "prompt": []object{{"type": "text", "text": text}}})
}

func (c *client) load(sid string) []object {
	c.session = sid
	c.send(2, "session/load", object{"cwd": c.cwd, "sessionId": sid, "mcpServers": []any{}})
	r, u := c.read(2)
	c.commands(r)
	return u
}

func (c *client) expect(id int, want string) []object {
	c.t.Helper()
	r, u := c.read(id)
	var text string
	for _, item := range u {
		switch item["sessionUpdate"] {
		case "agent_message_chunk":
			text += item["content"].(object)["text"].(string)
		case "user_message_chunk":
			c.t.Fatal("用户输入被重复发送")
		}
	}
	c.t.Logf("请求 %d，状态 %v，事件 %d，输出 %q", id, r["stopReason"], len(u), text)
	if r["stopReason"] != "end_turn" || strings.TrimSpace(text) != want {
		c.t.Fatalf("期望 %q", want)
	}
	return u
}

func remote(t *testing.T, path, sid string) string {
	t.Helper()
	d, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	var id string
	err = d.QueryRow("SELECT remote_id FROM sessions WHERE id=?", sid).Scan(&id)
	if err != nil || id == "" {
		t.Fatalf("没有云端会话 ID %v", err)
	}
	return id
}

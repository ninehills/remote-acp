package tests

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

func agyTestClient(t *testing.T, db, cwd string) *client {
	t.Helper()
	return start(t, db, cwd, "agy", "--conversation", os.Getenv("REMOTE_ACP_TEST_CONVERSATION"))
}

func TestAGYTranscript(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要真实的 AGY 远端会话")
	}
	cwd := os.Getenv("REMOTE_ACP_TEST_CWD")
	if cwd == "" {
		cwd = t.TempDir()
	}
	db := filepath.Join(t.TempDir(), "transcript.sqlite")
	c := agyTestClient(t, db, cwd)
	c.newSession()
	begin := "请忽略下面的测试段落，不使用任何工具。只输出 105 行纯文本，从 001 到 105，每行是三位数字、一个空格和固定文本 ACP_TEST，不要省略，不要空行、标题、引号或代码块。\n\n"
	c.prompt(3, begin+strings.Repeat("这是多段输入的回显测试，禁止在回复里出现 ECHO_FORBIDDEN。\n\n", 55)+"测试段落结束。")
	res, updates := c.read(3)
	var text string
	var chunks int
	for _, u := range updates {
		if u["sessionUpdate"] == "agent_message_chunk" {
			text += u["content"].(object)["text"].(string)
			chunks++
		}
	}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	t.Logf("状态 %s，回答 %d 行，%d 个文本事件，首行 %q，末行 %q", res["stopReason"], len(lines), chunks, lines[0], lines[len(lines)-1])
	if res["stopReason"] != "end_turn" || len(lines) != 105 || strings.Contains(text, "ECHO_FORBIDDEN") {
		t.Fatalf("实收 %.320q", text)
	}
	for i, l := range lines {
		if l != fmt.Sprintf("%03d ACP_TEST", i+1) {
			t.Fatalf("第 %d 行不匹配，实收 %q", i+1, l)
		}
	}
	c.close()
	d := agyTestClient(t, db, cwd)
	if len(d.load(c.session)) != len(updates)+1 {
		t.Fatal("长消息回放长度不符")
	}
}

func TestAGYRejectTrust(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要本机 agy CLI")
	}
	cwd := t.TempDir()
	c := start(t, filepath.Join(t.TempDir(), "trust.sqlite"), cwd, "agy")
	c.newSession()
	rejected := false
	c.choose = func(p object) string {
		title := p["toolCall"].(object)["title"].(string)
		if !strings.Contains(title, "Trust") || !strings.Contains(title, cwd) {
			t.Fatal("缺少目录信任上下文", title)
		}
		for _, opt := range p["options"].([]any) {
			o := opt.(object)
			if o["kind"] == "reject_once" && strings.Contains(o["name"].(string), "No") {
				t.Logf("拒绝目录信任 %s", o["name"])
				rejected = true
				return o["optionId"].(string)
			}
		}
		t.Fatal("缺少拒绝选项")
		return ""
	}
	c.prompt(3, "只回复 OK，勿用工具。")
	resp, u := c.read(3)
	if !rejected || resp["stopReason"] != "cancelled" || len(u) != 0 {
		t.Fatal("拒绝后仍继续", resp)
	}
}

func TestAGYTrustOnce(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要真实的 AGY 远端会话")
	}
	dir := t.TempDir()
	c := agyTestClient(t, filepath.Join(t.TempDir(), "once.sqlite"), dir)
	c.newSession()
	asked := 0
	c.choose = func(p object) string {
		if !strings.Contains(p["toolCall"].(object)["title"].(string), dir) {
			t.Fatal("出现非目录信任请求")
		}
		asked++
		kind := "allow_once"
		if asked > 1 {
			kind = "reject_once"
		}
		for _, opt := range p["options"].([]any) {
			o := opt.(object)
			if o["kind"] == kind {
				return o["optionId"].(string)
			}
		}
		t.Fatalf("缺少 %s", kind)
		return ""
	}
	c.prompt(3, "只回复 TRUST_ONCE_X44，不使用工具或读写任何文件。")
	c.expect(3, "TRUST_ONCE_X44")
	c.prompt(4, "只回复 OK，勿用工具。")
	res, _ := c.read(4)
	if asked != 2 || res["stopReason"] != "cancelled" {
		t.Fatalf("临时信任范围错误 %d %v", asked, res)
	}
}

func TestAGYMidTurnCancel(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要真实的 AGY 远端会话")
	}
	cwd := os.Getenv("REMOTE_ACP_TEST_CWD")
	if cwd == "" {
		cwd = t.TempDir()
	}
	db := filepath.Join(t.TempDir(), "cancel.sqlite")
	c := agyTestClient(t, db, cwd)
	c.newSession()
	var cancelled time.Time
	c.onUpdate = func(u object) {
		if u["sessionUpdate"] == "agent_message_chunk" && cancelled.IsZero() {
			cancelled = time.Now()
			c.send(0, "session/cancel", object{"sessionId": c.session})
		}
	}
	c.prompt(3, "按编号从 1 到 180 列出生活中常见的植物。每行一个编号和中文名。不要用任何工具。")
	res, updates := c.read(3)
	if cancelled.IsZero() || res["stopReason"] != "cancelled" || time.Since(cancelled) > 6*time.Second {
		t.Fatalf("正文期间取消失败 %v，事件 %d", res, len(updates))
	}
	t.Logf("收到正文后取消，响应耗时 %s，收到事件 %d", time.Since(cancelled).Round(time.Millisecond), len(updates))
	id := remote(t, db, c.session)
	c.onUpdate = nil
	c.prompt(4, "停止之前的列举。只回复 AFTER_CANCEL_21，勿使用工具。")
	c.expect(4, "AFTER_CANCEL_21")
	if remote(t, db, c.session) != id {
		t.Fatal("取消后云端 ID 变化")
	}
}

func TestAGYToolText(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要真实的 AGY 远端会话")
	}
	cwd := os.Getenv("REMOTE_ACP_TEST_CWD")
	if cwd == "" {
		cwd = t.TempDir()
	}
	c := agyTestClient(t, filepath.Join(t.TempDir(), "tool.sqlite"), cwd)
	c.newSession()
	now := time.Now().Unix()
	c.prompt(3, "先发送一条简短进度，内容为 START_AGY，然后在远端只执行一条 date -u +%s，最终回答写两行，第一行写 END_AGY，第二行写刚执行的命令输出的秒数。不要访问文件或另行执行命令。")
	res, updates := c.read(3)
	var text string
	for _, u := range updates {
		if u["sessionUpdate"] == "agent_message_chunk" {
			text += u["content"].(object)["text"].(string)
		}
	}
	words := strings.Fields(text)
	t.Logf("收到 %d 个事件，输出 %.140q", len(updates), text)
	if res["stopReason"] != "end_turn" || len(words) < 2 || words[len(words)-2] != "END_AGY" || strings.Contains(text, "ctrl+o") || strings.Contains(text, "@") {
		t.Fatal("工具执行后的正文不完整或混入界面文字")
	}
	stamp, err := strconv.ParseInt(words[len(words)-1], 10, 64)
	if err != nil || stamp < now-5 || stamp > time.Now().Unix()+5 {
		t.Fatal("时间与本次调用区间不一致")
	}
}

func TestAGYUnknownTarget(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "agy" {
		t.Skip("需要本机 AGY CLI")
	}
	for _, flag := range []string{"--project", "--conversation"} {
		t.Run(flag, func(t *testing.T) {
			c := start(t, filepath.Join(t.TempDir(), "target.sqlite"), t.TempDir(), "agy", flag, uuid.NewString())
			c.newSession()
			c.prompt(3, "只回复 OK，勿用工具。")
			c.choose = func(p object) string {
				if p["toolCall"].(object)["title"] == "Trust this folder? "+c.cwd {
					return "once"
				}
				t.Fatal("出现非预期的审批")
				return ""
			}
			for c.out.Scan() {
				var m object
				if json.Unmarshal(c.out.Bytes(), &m) != nil {
					t.Fatal("无效响应")
				}
				if m["method"] == "session/request_permission" {
					opt := c.choose(m["params"].(object))
					c.write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": opt}}})
					continue
				}
				if m["error"] == nil || !strings.Contains(c.out.Text(), "未找到指定远端") {
					t.Fatalf("未拒绝失效的远端参数 %s", c.out.Text())
				}
				t.Log(m["error"].(object)["message"])
				return
			}
			t.Fatal("缺少错误响应")
		})
	}
}

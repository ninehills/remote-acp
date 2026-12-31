package tests

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/terminal"
	_ "modernc.org/sqlite"
)

func TestCodexInvalidEnv(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "codex" {
		t.Skip("需要本机 Codex Cloud CLI")
	}
	c := start(t, filepath.Join(t.TempDir(), "env.sqlite"), t.TempDir(), "codex", "--env", "remote-acp-nonexistent-"+uuid.NewString())
	c.newSession()
	c.prompt(3, "只回复 OK，勿使用工具。")
	c.failure(3, -32603)
	if !strings.Contains(c.out.Text(), "--env") {
		t.Fatalf("未识别环境错误 %s", c.out.Text())
	}
	t.Log("无效的云端环境返回明确错误")
}

func TestCodexMidTurnCancel(t *testing.T) {
	if os.Getenv("REMOTE_ACP_LIVE") != "codex" {
		t.Skip("需要真实的 Codex Cloud 会话")
	}
	db := filepath.Join(t.TempDir(), "active.sqlite")
	c := start(t, db, t.TempDir(), "codex", "--env", os.Getenv("REMOTE_ACP_ENV"))
	c.newSession()
	conn, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	c.prompt(3, "请写一篇两千字的中文科普文章，介绍雨滴的形成过程。不要调用工具、读取或修改文件。")
	var id string
	for deadline := time.Now().Add(100 * time.Second); id == "" && time.Now().Before(deadline); {
		if err = conn.QueryRow("SELECT remote_id FROM sessions WHERE id=?", c.session).Scan(&id); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("等待 thread.started 超时")
	}
	started := time.Now()
	c.send(0, "session/cancel", object{"sessionId": c.session})
	res, updates := c.read(3)
	if res["stopReason"] != "cancelled" || time.Since(started) > 6*time.Second {
		t.Fatalf("云端回合取消失败 %v", res)
	}
	t.Logf("已捕获 thread.started，取消时收到事件 %d，响应耗时 %s", len(updates), time.Since(started).Round(time.Millisecond))
	c.prompt(4, "上一轮已经结束。只回复 AFTER_CODEX_CANCEL_6，不加任何解释或标点，勿使用工具。")
	c.expect(4, "AFTER_CODEX_CANCEL_6")
	if id != remote(t, db, c.session) {
		t.Fatal("取消后线程 ID 变化")
	}
}

func checkCodexStatus(t *testing.T, thread, model, effort string) {
	t.Helper()
	cmd := exec.Command("codex", "resume", "--cloud", "--no-alt-screen", thread)
	cmd.Dir = t.TempDir()
	p, err := terminal.Open(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(time.Minute)
	sent := false
	for {
		select {
		case <-timeout:
			t.Fatal("读取 Codex Cloud /status 超时")
		case <-p.EOF:
			t.Fatal("Codex Cloud /status 意外退出")
		case <-p.Reports:
		case <-tick.C:
			screen := p.Screen(false)
			if !sent && strings.Contains(screen, "›") && strings.Contains(strings.ToLower(screen), "gpt-") {
				if err := p.Keys("/status"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(200 * time.Millisecond)
				if err := p.Keys("\r"); err != nil {
					t.Fatal(err)
				}
				sent = true
			}
			for line := range strings.SplitSeq(screen, "\n") {
				status, ok := strings.CutPrefix(strings.TrimSpace(line), "Model:")
				if !sent || !ok || !strings.Contains(status, "(reasoning ") {
					continue
				}
				status = strings.TrimSpace(status)
				slug := strings.ReplaceAll(strings.ToLower(status), " ", "-")
				if !strings.HasPrefix(slug, model+"-") || !strings.Contains(status, "(reasoning "+effort+")") {
					t.Fatalf("云端模型或思考等级不符，期望 %s %s，实际 %s", model, effort, status)
				}
				t.Logf("Codex Cloud /status 确认 %s", status)
				return
			}
		}
	}
}

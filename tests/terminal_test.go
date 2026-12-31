package tests

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/buildkite/osc7501"
)

const (
	terminalID    = "00000000-0000-4000-8000-000000000004"
	terminalInput = "────────────\r\n>\r\n────────────\r\n"
	terminalClear = "\x1b[2J\x1b[H"
)

type testTerminal struct {
	*bufio.Reader
	io.Writer
}

func (p testTerminal) expect(want string) {
	got := make([]byte, len(want))
	if _, err := io.ReadFull(p, got); err != nil || string(got) != want {
		os.Exit(4)
	}
}

func (p testTerminal) write(s string) {
	_, _ = io.WriteString(p.Writer, s)
}

func (p testTerminal) report(state, kind, msg string) {
	p.write(string((osc7501.Report{State: state, Kind: kind, Msg: msg, App: "antigravity", Progress: -1}).Encode()))
}

func runTerminal() {
	mode := os.Getenv("REMOTE_ACP_PTY_TEST")
	if mode == "tck" && len(os.Args) == 2 && os.Args[1] == "acp" {
		runNativeCLI()
		return
	}
	if len(os.Args) == 3 && os.Args[2] == "models" {
		if mode == "model" || mode == "tck" {
			fmt.Println("selected-model\tSelected Model")
		}
		return
	}
	time.AfterFunc(12*time.Second, func() { os.Exit(10) })
	if len(os.Args) < 4 || os.Args[1] != "--remote-agent" || os.Getenv("AGY_CLI_OSC7501") != "on" || !strings.Contains(os.Args[3], `"altScreenMode":"never"`) {
		os.Exit(2)
	}
	stty := exec.Command("stty", "raw", "-echo")
	stty.Stdin = os.Stdin
	if stty.Run() != nil {
		os.Exit(3)
	}
	r := testTerminal{bufio.NewReader(os.Stdin), os.Stdout}
	assertRead, write, report := r.expect, r.write, r.report
	write(osc7501.Query[:4])
	time.Sleep(12 * time.Millisecond)
	write(osc7501.Query[4:])
	assertRead(osc7501.Query)
	write("\x1b[c")
	assertRead("\x1b[?62;1;6;22c")
	write("\x1b[6n")
	assertRead("\x1b[1;1R")
	const input, clear = terminalInput, terminalClear
	write("  PRIVATE_SENTINEL\r\n" + input)
	report("idle", "", "")
	if mode == "tck" {
		r.runTCK()
		return
	}
	prompt := "\x1b[200~sample\x1b[201~\r"
	if mode == "lists" {
		prompt = "\x1b[200~sample\n\n" + planMode + "\n\n" + runtimeNote + "\x1b[201~\r"
	}
	if mode == "images" {
		for i, mime := range []string{"image/png", "image/jpeg"} {
			assertRead("\x1b[200~")
			path, err := r.ReadString('\x1b')
			if err != nil {
				os.Exit(15)
			}
			assertRead("[201~")
			data, err := os.ReadFile(strings.TrimSuffix(path, "\x1b"))
			if err != nil || http.DetectContentType(data) != mime {
				os.Exit(16)
			}
			// 在确认第 i 张图片前探测终端，提前送出的下一张图片或正文会打乱回包顺序。
			write("\x1b[c")
			assertRead("\x1b[?62;1;6;22c")
			write(clear + fmt.Sprintf("  📎 %d media attached\r\n", i+1) + input)
		}
	}
	if mode == "model" {
		if len(os.Args) != 6 || os.Args[4] != "--model" || os.Args[5] != "selected-model" {
			os.Exit(12)
		}
		pipe, err := os.OpenFile(os.Getenv("REMOTE_ACP_STATUS_PIPE"), os.O_WRONLY, 0)
		if err != nil {
			os.Exit(13)
		}
		_, _ = fmt.Fprintln(pipe, `{"model":{"id":"old-model"}}`)
		received := make(chan struct{})
		go func() {
			assertRead(prompt)
			close(received)
		}()
		select {
		case <-received:
			os.Exit(14)
		case <-time.After(750 * time.Millisecond):
		}
		_, _ = fmt.Fprintln(pipe, `{"model":{"id":"selected-model"}}`)
		_ = pipe.Close()
		<-received
	} else {
		assertRead(prompt)
	}
	report("working", "", "")
	switch os.Getenv("REMOTE_ACP_PTY_TEST") {
	case "images":
		write(clear + "> sample\r\n\r\n  收到两张图片\r\n\r\n" + input)
		report("done", "", "Task complete")
	case "lists":
		const prefix = "> sample\r\n\r\n  配置如下：\r\n\r\n  • CPU：A • B\r\n  •"
		write(clear + prefix + "\r\n" + input)
		time.Sleep(850 * time.Millisecond)
		write(clear + prefix + " 内存\r\n      • 可用\r\n      • 交换区\r\n  • 系统\r\n\r\n    • 代码里的符号\r\n\r\n  ~~~text\r\n  • 原样\r\n  ~~~\r\n" + input)
		report("done", "", "Task complete")
	case "orphan":
		cmd := exec.Command("sh", "-c", "trap '' HUP INT TERM; echo $$ > attached; exec sleep 10")
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if cmd.Start() != nil {
			os.Exit(11)
		}
		for {
			if _, err := os.Stat("attached"); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		os.Exit(8)
	case "exit":
		os.Exit(9)
	case "error":
		report("error", "", "PRIVATE_SENTINEL")
	case "quota":
		write(clear + "  PRIVATE_SENTINEL\r\n\r\n⚠ Send Message Error\r\n  ⎿  Failed to send message: resource_exhausted: PRIVATE_SENTINEL\r\n" + input)
		report("done", "", "Task complete")
	default:
		const question = "选择颜色\r\n\r\n> 1. 青色\r\n  2. 橙色\r\n  3. Write-in\r\n\r\n↑/↓ navigate  enter select  esc skip\r\n"
		write(clear + question)
		report("blocked", "question", "选择颜色")
		switch os.Getenv("REMOTE_ACP_PTY_TEST") {
		case "exit-blocked":
			time.Sleep(850 * time.Millisecond)
			os.Exit(8)
		case "redraw", "changed":
			for {
				if _, err := os.Stat("answering"); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			write(clear)
			_ = os.WriteFile("cleared", []byte("1"), 0600)
			time.Sleep(210 * time.Millisecond)
			if os.Getenv("REMOTE_ACP_PTY_TEST") == "changed" {
				write(strings.ReplaceAll(question, "橙色", "红色"))
				keys, _ := r.ReadString('\x03')
				_ = os.WriteFile("keys", []byte(keys), 0600)
				return
			}
			write(question)
		}
		assertRead("\x1b[B\r")
		report("working", "", "")
		write(clear + "> sample\r\n\r\n  开始\r\n\r\n● Ran (date)\r\n\r\n  橙色\r\n  结束\r\n\r\n" + input)
		report("done", "", "橙色")
	}
	_, _ = r.ReadString('\x03')
	write("\r\nResume with --remote-agent -c (or command below):\r\nagy --remote-agent --conversation=" + terminalID + "\r\n")
}

func terminalFixture(t *testing.T, mode string) string {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(exe, filepath.Join(dir, "agy")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("REMOTE_ACP_PTY_TEST", mode)
	return dir
}

func TestTerminal(t *testing.T) {
	for _, mode := range []string{"lists", "images", "question", "model", "redraw", "changed", "error", "quota", "exit", "orphan", "exit-blocked"} {
		t.Run(mode, func(t *testing.T) {
			dir := terminalFixture(t, mode)
			db := filepath.Join(dir, "pty.sqlite")
			c := start(t, db, dir, "agy")
			if mode == "model" {
				c.newSelected("model", "selected-model")
			} else {
				c.newSession()
			}
			if mode == "images" {
				first, _ := imageBlock(t, 32, "image/png")
				second, _ := imageBlock(t, 32, "image/jpeg")
				blob := object{"uri": "file:///image.jpg", "mimeType": "image/jpeg", "blob": second["data"]}
				c.sendBlocks(3, object{"type": "text", "text": "sample"}, first, object{"type": "resource", "resource": blob})
				c.expect(3, "收到两张图片")
				return
			}
			started := time.Now()
			if mode == "lists" {
				request := t3Envelope("sample", planMode+t3LocalTools) + "\n" + runtimeNote + "\n\n" + linkingNote
				c.prompt(3, request)
				chunks := c.expect(3, "配置如下：\n\n- CPU：A • B\n- 内存\n    - 可用\n    - 交换区\n- 系统\n\n  • 代码里的符号\n\n~~~text\n• 原样\n~~~")
				if len(chunks) < 2 {
					t.Fatal("列表未流式发送")
				}
				c.close()
				d := start(t, db, dir, "agy")
				history := d.load(c.session)
				if len(history) != len(chunks)+1 || history[0]["content"].(object)["text"] != request || !reflect.DeepEqual(history[1:], chunks) {
					t.Fatal("列表实时输出与历史回放不一致")
				}
				return
			}
			c.prompt(3, "sample")
			if mode == "exit-blocked" {
				if !c.out.Scan() || !strings.Contains(c.out.Text(), "session/request_permission") {
					t.Fatal("未收到问题")
				}
				for c.out.Scan() {
					var m object
					if json.Unmarshal(c.out.Bytes(), &m) != nil {
						t.Fatal("无效的标准输出")
					}
					if m["method"] == "$/cancel_request" {
						continue
					}
					if m["id"] != float64(3) || m["error"] == nil {
						t.Fatal("审批期间异常退出未报错", m)
					}
					return
				}
				t.Fatal("未收到异常退出响应")
			}
			redraw := func() {
				if err := os.WriteFile(filepath.Join(dir, "answering"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				waitChild(t, filepath.Join(dir, "cleared"))
			}
			if mode == "changed" {
				var m object
				if !c.out.Scan() || json.Unmarshal(c.out.Bytes(), &m) != nil || m["method"] != "session/request_permission" {
					t.Fatal("缺少审批请求")
				}
				redraw()
				c.write(object{"id": m["id"], "result": object{"outcome": object{"outcome": "selected", "optionId": "2"}}})
				c.failure(3, -32603)
				keys, err := os.ReadFile(filepath.Join(dir, "keys"))
				if err != nil || strings.ContainsAny(string(keys), "\r\n") || strings.Contains(string(keys), "[B") {
					t.Fatal("选项改变后写入了选择", err, string(keys))
				}
				return
			}
			if mode != "question" && mode != "redraw" && mode != "model" {
				c.failure(3, -32603)
				if mode == "orphan" {
					expectGone(t, waitChild(t, filepath.Join(dir, "attached")))
				}
				if mode == "orphan" && time.Since(started) > 4*time.Second {
					t.Fatal("子进程占用终端导致退出挂起")
				}
				conn, err := sql.Open("sqlite", db)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				var id string
				var count int
				if err = conn.QueryRow("SELECT remote_id, (SELECT count(*) FROM events) FROM sessions").Scan(&id, &count); err != nil || id != "" || count != 1 {
					t.Fatalf("失败时写入无效映射或泄漏界面信息 %q %d %v", id, count, err)
				}
				return
			}
			c.choose = func(p object) string {
				if mode == "redraw" {
					redraw()
				}
				options := p["options"].([]any)
				if p["toolCall"].(object)["title"] != "选择颜色" || len(options) != 3 || options[1].(object)["name"] != "橙色" {
					t.Fatal(p)
				}
				return options[1].(object)["optionId"].(string)
			}
			c.expect(3, "开始\n\n橙色\n结束")
			if remote(t, db, c.session) != terminalID {
				t.Fatal("远端 ID 不匹配")
			}
			c.close()
			d := start(t, db, dir, "agy")
			replay := d.load(c.session)
			if len(replay) != 4 || replay[1]["sessionUpdate"] != "agent_message_chunk" || replay[1]["content"].(object)["text"] != "选择颜色" || replay[2]["sessionUpdate"] != "user_message_chunk" || replay[2]["content"].(object)["text"] != "橙色" {
				t.Fatal("问答回放不完整", fmt.Sprint(replay))
			}
		})
	}
}

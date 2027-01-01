package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
)

type diagnostic struct{ b bytes.Buffer }

func (d *diagnostic) Write(p []byte) (int, error) {
	// Codex 将根因放在多行警告之后的 Caused by 段落。
	const limit = 8192
	n := len(p)
	if n > limit {
		p = p[n-limit:]
	}
	if extra := d.b.Len() + len(p) - limit; extra > 0 {
		d.b.Next(extra)
	}
	d.b.Write(p)
	return n, nil
}

func (d *diagnostic) addEvent(e event) {
	var detail struct{ Message string }
	if json.Unmarshal(e.Error, &detail) != nil {
		_ = json.Unmarshal(e.Error, &detail.Message)
	}
	_, _ = fmt.Fprintln(d, e.Message, detail.Message)
}

func rpcCode(msg string) int {
	const prefix = "rpcstatus { code: "
	i := strings.LastIndex(msg, prefix)
	if i < 0 {
		return 0
	}
	number, _, _ := strings.Cut(msg[i+len(prefix):], ",")
	code, err := strconv.Atoi(number)
	if err != nil || code < 1 || code > 16 {
		return 0
	}
	return code
}

func (s *stream) failure(exit error, stderr string) error {
	// stderr 和 JSONL 可能包含提示词、令牌或本地路径。只向客户端返回已识别的状态。
	msg := strings.ToLower(stderr + "\n" + s.problem.b.String())
	code := rpcCode(msg)
	detail := ""
	if code != 0 {
		detail = fmt.Sprintf("，gRPC %d", code)
	}
	inspect := "请在 Codex 客户端核对原会话"
	if id, err := uuid.Parse(s.turn.Remote); err == nil {
		inspect = "请运行 codex resume --cloud " + id.String() + " 核对记录"
	}
	switch {
	case strings.Contains(msg, "turn/start failed") || strings.Contains(msg, "before retrying submission"):
		if code == 9 {
			detail += "，云端状态未就绪"
		}
		return fmt.Errorf("未收到 Codex Cloud 的提交确认（turn/start%s），未自动重发。%s。若消息未送达，请在原会话重发", detail, inspect)
	case code == 16 || strings.Contains(msg, "login") || strings.Contains(msg, "unauthorized"):
		return acp.NewAuthRequired("请先运行 codex login")
	case strings.Contains(msg, "waiting for approval or user input"):
		return errors.New("云端线程正在等待审批或用户输入，请在 Codex 交互客户端中继续")
	case strings.Contains(msg, "thread/resume failed") || strings.Contains(msg, "thread not found"):
		return fmt.Errorf("无法恢复 Codex Cloud 原会话（thread/resume%s）。%s，并检查当前账号和工作区", detail, inspect)
	case strings.Contains(msg, "model") && (strings.Contains(msg, "unsupported") || strings.Contains(msg, "not available") || strings.Contains(msg, "not found") || strings.Contains(msg, "invalid model")):
		return errors.New("所选模型在 Codex Cloud 中不可用，请用 /model --refresh 刷新列表")
	case strings.Contains(msg, "environment") || s.turn.Target != "" && s.turn.Remote == "" && code == 3:
		return errors.New("云端环境不可用，请检查 --env")
	case s.started:
		return fmt.Errorf("云端已开始本轮，未能正常结束（turn.started%s）。%s，避免重复执行", detail, inspect)
	case s.turn.Remote != "":
		return fmt.Errorf("云端续聊中断（exec resume%s）。%s，确认消息未送达后再重发", detail, inspect)
	case exit != nil:
		return fmt.Errorf("codex exec --cloud 异常退出 (%w)", exit)
	default:
		return errors.New("云端回合失败或缺少 turn.completed")
	}
}

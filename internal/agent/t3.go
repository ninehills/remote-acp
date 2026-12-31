package agent

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/coder/acp-go-sdk"
)

const (
	t3Open      = "<user_request>\n"
	t3Separator = "\n</user_request>\n\n<t3_code_instructions>\n"
	t3Runtime   = "<runtime_info>In case you're asked: you are running in T3 Code"
)

// T3 回放时需要原始摘要。只替换发送副本中的文本块，避免改写 SQLite 的输入。
func remoteRequest(blocks []acp.ContentBlock) ([]acp.ContentBlock, string) {
	var guidance string
	requestEnd := 1
	for i, b := range blocks {
		if b.Text == nil {
			continue
		}
		user, mode, ok := t3Request(b.Text.Text)
		if ok {
			blocks = slices.Clone(blocks)
			blocks[i] = acp.TextBlock(user)
			requestEnd = i + 1
			guidance = mode
			break
		}
	}
	// 运行信息通常单独放在图片之后，切换模型时也可以独立出现。
	for len(blocks) > requestEnd {
		last := blocks[len(blocks)-1].Text
		if last == nil || (guidance == "" && !strings.HasPrefix(last.Text, t3Runtime)) || strings.TrimSpace(last.Text) == "" {
			break
		}
		info, ok := runtimeInfo(last.Text)
		if !ok {
			break
		}
		blocks = blocks[:len(blocks)-1]
		guidance += info
	}
	return blocks, guidance
}

func t3Request(text string) (string, string, bool) {
	body, ok := strings.CutPrefix(text, t3Open)
	if !ok {
		return "", "", false
	}
	// 正文可以引用另一份完整的 T3 消息。
	end := strings.LastIndex(body, t3Separator)
	if end < 0 {
		return "", "", false
	}
	block, tail, ok := strings.Cut(body[end+len(t3Separator):], "\n</t3_code_instructions>")
	tag := strings.LastIndex(block, "\n\n[T3 Code ")
	if !ok || tag < 0 {
		return "", "", false
	}
	mode := block[:tag]
	sum := sha256.Sum256([]byte(mode))
	if block[tag:] != fmt.Sprintf("\n\n[T3 Code %x]", sum[:8]) {
		return "", "", false
	}
	title, _, _ := strings.Cut(mode, "\n")
	if title != "## T3 Code interaction mode: Default" && title != "## T3 Code interaction mode: Plan" {
		return "", "", false
	}
	for _, sep := range []string{"\n## ", "\n### ", "\nDeferred T3 tools:", "\nACP fallback:"} {
		mode, _, _ = strings.Cut(mode, sep)
	}
	info, ok := runtimeInfo(tail)
	return body[:end], "\n\n" + strings.TrimSpace(mode) + info, ok
}

func runtimeInfo(text string) (string, bool) {
	text = strings.TrimSpace(text)
	var info string
	if strings.HasPrefix(text, "<runtime_info>") {
		head, rest, ok := strings.Cut(text, "</runtime_info>")
		if !ok {
			return "", false
		}
		info = "\n\n" + head + "</runtime_info>"
		text = strings.TrimSpace(rest)
	}
	if strings.HasPrefix(text, "<pull_request_linking>") {
		_, rest, ok := strings.Cut(text, "</pull_request_linking>")
		if !ok {
			return "", false
		}
		text = strings.TrimSpace(rest)
	}
	if strings.HasPrefix(text, "Use `t3_feedback` ") || strings.HasPrefix(text, "`t3_feedback` reports ") {
		_, text, _ = strings.Cut(text, "\n")
		text = strings.TrimSpace(text)
	}
	if strings.HasPrefix(text, "<workspace_folders>") && strings.HasSuffix(text, "</workspace_folders>") {
		return info + "\n\n" + text, true
	}
	return info, text == ""
}

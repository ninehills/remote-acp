package agy

import (
	"errors"
	"strings"
	"unicode"

	"github.com/google/uuid"
)

func body(frame string) (string, bool) {
	lines := strings.Split(frame, "\n")
	for i := len(lines) - 2; i > 0; i-- {
		if strings.TrimSpace(lines[i]) == ">" && strings.HasPrefix(lines[i-1], "────────") && strings.HasPrefix(lines[i+1], "────────") {
			return strings.TrimRight(strings.Join(lines[:i-1], "\n"), "\n "), true
		}
	}
	return "", false
}

func project(frame string) (string, string) {
	_, s, ok := strings.Cut(frame, "Remote project:")
	if !ok {
		return "", ""
	}
	line, _, _ := strings.Cut(s, "\n")
	i := strings.LastIndex(line, " (")
	if i < 0 {
		return "", ""
	}
	id := strings.TrimSuffix(strings.TrimSpace(line[i+2:]), ")")
	if uuid.Validate(id) != nil {
		return "", ""
	}
	return strings.TrimSpace(line[:i]), id
}

type textStream struct{ base, prev, sent string }

func (s *textStream) failure(frame string) error {
	lines := strings.Split(strings.TrimPrefix(frame, s.base), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], "> ") {
			break
		}
		if strings.TrimSpace(lines[i]) != "⚠ Send Message Error" {
			continue
		}
		if strings.Contains(strings.Join(lines[i:], "\n"), "resource_exhausted") {
			return errors.New("AGY 云端资源已用尽，请等待运行中的环境停止后重试")
		}
		return errors.New("AGY 未能发送消息，请在 agy agentview --remote-agent 中检查")
	}
	return nil
}

func (s *textStream) delta(frame, msg string, final bool) string {
	txt, ok := body(frame)
	if !ok {
		return ""
	}
	txt = strings.TrimPrefix(txt, s.base)
	lines := strings.Split(txt, "\n")
	i := len(lines) - 1
	for i >= 0 && !strings.HasPrefix(lines[i], "> ") {
		i--
	}
	if i < 0 {
		return ""
	}
	var answer []string
	inText := false
	for i++; i < len(lines); i++ {
		line := lines[i]
		if line == "" {
			if inText {
				answer = append(answer, "")
			}
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			inText = false
			continue
		}
		if !inText && lines[i-1] != "" {
			continue
		}
		inText = true
		answer = append(answer, line[2:])
	}
	text := strings.TrimRight(strings.Join(answer, "\n"), "\n ")
	if final && text == "" && msg != "Task complete" {
		text = msg
	}
	if !final {
		candidate := text
		if !strings.HasPrefix(text, s.prev) {
			text = ""
		} else {
			text = s.prev
		}
		s.prev = candidate
	}
	if !strings.HasPrefix(text, s.sent) {
		return ""
	}
	delta := text[len(s.sent):]
	s.sent = text
	return delta
}

func validPrompt(prompt string) bool {
	for _, r := range prompt {
		if unicode.IsControl(r) && !strings.ContainsRune("\r\n\t", r) {
			return false
		}
	}
	return true
}

package agent

import (
	"context"
	"strings"

	"github.com/coder/acp-go-sdk"
)

// 保留终端原文，实时输出和旧会话回放都在发送前转换为 Markdown。
func (s *server) send(ctx context.Context, id acp.SessionId, u acp.SessionUpdate, md *agyMarkdown) error {
	if s.db.Scope().Backend == "agy" {
		if u.UserMessageChunk != nil {
			*md = agyMarkdown{}
		}
		if a := u.AgentMessageChunk; a != nil && a.Content.Text != nil && a.Meta["remote-acp/agy"] == nil {
			a.Content.Text.Text = md.chunk(a.Content.Text.Text)
		}
	}
	return s.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: u})
}

type agyMarkdown struct {
	line      string
	fence     string
	maxIndent int
}

func (m *agyMarkdown) chunk(text string) string {
	var out strings.Builder
	for part := range strings.SplitAfterSeq(text, "\n") {
		prefix := len(m.line)
		m.line += part
		body := strings.TrimLeft(m.line, " ")
		indent := len(m.line) - len(body)
		// AGY 的子列表每级缩进四格，代码示例另加两格。圆点可能单独占据一个分块的末尾。
		bullet := m.fence == "" && indent%4 == 0 && indent <= m.maxIndent && (strings.HasPrefix(body, "• ") || body == "•")
		if bullet && indent >= prefix {
			at := indent - prefix
			part = part[:at] + "-" + part[at+len("•"):]
		}
		out.WriteString(part)
		if !strings.HasSuffix(part, "\n") {
			continue
		}
		switch {
		case m.fence != "":
			if strings.HasPrefix(body, m.fence) && strings.TrimSpace(body[len(m.fence):]) == "" {
				m.fence = ""
			}
		case strings.HasPrefix(body, "```") || strings.HasPrefix(body, "~~~"):
			m.fence = body[:3]
		case bullet:
			m.maxIndent = indent + 4
		case indent == 0 && body != "\n":
			m.maxIndent = 0
		}
		m.line = ""
	}
	return out.String()
}

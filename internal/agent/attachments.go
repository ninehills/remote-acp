package agent

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
)

var attachmentLine = regexp.MustCompile(`^\[Attached (image|file) "([^\r\n]*)" is saved at: (.+?)(?: \(text extracted to: (.+)\))?\]$`)
var attachmentExtension = regexp.MustCompile(`(?i)^(?:-[a-z0-9]{1,10})?\.[a-z0-9]{1,10}$`)
var extractedSuffix = regexp.MustCompile(`^(?:-v[0-9]+)?\.txt$`)

func (p *promptInput) attachments(text string) (string, error) {
	if !strings.Contains(text, "[Attached ") {
		return text, nil
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		m := attachmentLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		kind, name, file, extracted := m[1], m[2], m[3], m[4]
		if kind == "image" && p.inline > 0 {
			lines[i] = "[随消息附带图片 " + name + "]"
			p.inline--
			continue
		}
		data, err := readAttachment(file, extracted)
		if err != nil {
			return "", err
		}
		p.attachedBytes += len(data)
		if p.attachedBytes > 80<<20 {
			return "", acp.NewInvalidParams("本轮文件总大小超过 80 MiB，请分开发送")
		}
		if kind == "image" {
			if err = p.image(data, http.DetectContentType(data)); err != nil {
				return "", err
			}
			lines[i] = "[随消息附带图片 " + name + "]"
			continue
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return "", acp.NewInvalidParams("此附件没有可用的文本，请转为 UTF-8 文本或图片后发送")
		}
		lines[i] = fmt.Sprintf("<attachment name=%q>\n%s\n</attachment>", name, data)
	}
	return strings.Join(lines, "\n"), nil
}

// T3 对普通文件只发送路径。只允许当前线程附件目录中的常规文件及其配套文本，避免从提示词读取任意本地路径。
func readAttachment(file, extracted string) ([]byte, error) {
	denied := acp.NewInvalidParams("无法确认附件属于当前 T3 Code 会话，请重新上传或使用 ACP 内嵌资源")
	thread := os.Getenv("T3CODE_THREAD_ID")
	if len(thread) != 36 || uuid.Validate(thread) != nil {
		return nil, denied
	}
	root := os.Getenv("T3CODE_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, denied
		}
		root = filepath.Join(home, ".t3")
	}
	dir := filepath.Join(root, "userdata", "attachments")
	base := filepath.Base(file)
	id, ok := strings.CutPrefix(base, strings.ToLower(thread)+"-")
	if !ok || len(id) <= 36 || uuid.Validate(id[:36]) != nil || !attachmentExtension.MatchString(id[36:]) || file != filepath.Join(dir, base) {
		return nil, denied
	}
	if extracted != "" {
		suffix, ok := strings.CutPrefix(extracted, file)
		if !ok || !extractedSuffix.MatchString(suffix) {
			return nil, denied
		}
		file = extracted
	}
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, denied
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, denied
	}
	const limit = 10 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, denied
	}
	if len(data) > limit {
		return nil, acp.NewInvalidParams("单个文件的内容超过 10 MiB，请分开发送")
	}
	return data, nil
}

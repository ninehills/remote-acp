package agent

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/coder/acp-go-sdk"
)

type promptInput struct {
	text          string
	images        []string
	dir           string
	inline        int
	attachedBytes int
}

func (p *promptInput) close() {
	if p.dir != "" {
		_ = os.RemoveAll(p.dir)
	}
}

func (p *promptInput) prepare(blocks []acp.ContentBlock) error {
	for _, b := range blocks {
		if b.Image != nil {
			p.inline++
		}
	}
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			text, err := p.attachments(b.Text.Text)
			if err != nil {
				return err
			}
			parts = append(parts, text)
		case b.Image != nil:
			data, err := base64.StdEncoding.DecodeString(b.Image.Data)
			if err != nil {
				return acp.NewInvalidParams("图片的 Base64 数据无效")
			}
			if err = p.image(data, b.Image.MimeType); err != nil {
				return err
			}
		case b.ResourceLink != nil:
			parts = append(parts, fmt.Sprintf("%s <%s>", b.ResourceLink.Name, b.ResourceLink.Uri))
		case b.Resource != nil:
			res := b.Resource.Resource
			if r := res.TextResourceContents; r != nil {
				parts = append(parts, r.Text)
				continue
			}
			r := res.BlobResourceContents
			if r == nil {
				return acp.NewInvalidParams("附件内容为空")
			}
			data, err := base64.StdEncoding.DecodeString(r.Blob)
			if err != nil {
				return acp.NewInvalidParams("附件的 Base64 数据无效")
			}
			mime := http.DetectContentType(data)
			if r.MimeType != nil {
				mime = *r.MimeType
			}
			if strings.HasPrefix(mime, "image/") {
				if err = p.image(data, mime); err != nil {
					return err
				}
				continue
			}
			if !utf8.Valid(data) {
				return acp.NewInvalidParams("请提供 UTF-8 文本或图片附件")
			}
			parts = append(parts, string(data))
		default:
			return acp.NewInvalidParams("仅支持文本、图片、内嵌资源和资源链接")
		}
	}
	p.text = strings.Join(parts, "\n")
	if len(p.images) > 0 && strings.TrimSpace(p.text) == "" {
		p.text = "请查看所附图片。"
	}
	if strings.TrimSpace(p.text) == "" || strings.ContainsRune(p.text, 0) {
		return acp.NewInvalidParams("无效的提示词或文本附件")
	}
	return nil
}

func (p *promptInput) image(data []byte, mime string) error {
	if mime == "image/jpg" {
		mime = "image/jpeg"
	}
	actual := http.DetectContentType(data)
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}[actual]
	if ext == "" || mime != actual {
		return acp.NewInvalidParams("图片格式无效或与声明不符，支持 PNG、JPEG、WebP 和 GIF")
	}
	if p.dir == "" {
		var err error
		p.dir, err = os.MkdirTemp("", "remote-acp-images-")
		if err != nil {
			return errors.New("创建图片临时目录失败")
		}
	}
	name := filepath.Join(p.dir, fmt.Sprintf("%d%s", len(p.images)+1, ext))
	if err := os.WriteFile(name, data, 0600); err != nil {
		return errors.New("写入临时图片失败")
	}
	p.images = append(p.images, name)
	return nil
}

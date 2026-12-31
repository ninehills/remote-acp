package tests

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func (c *client) sendBlocks(id int, blocks ...object) {
	c.t.Helper()
	c.send(id, "session/prompt", object{"sessionId": c.session, "prompt": blocks})
}

func imageBlock(t *testing.T, size int, mime string) (object, string) {
	t.Helper()
	names := []string{"红", "绿", "蓝", "黄"}
	colors := []color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 0, 255}}
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	var answer string
	for i, v := range rand.Perm(4) {
		answer += names[v]
		draw.Draw(img, image.Rect(i*size/4, 0, (i+1)*size/4, size), image.NewUniform(colors[v]), image.Point{}, draw.Src)
	}
	var b bytes.Buffer
	var err error
	if mime == "image/png" {
		encoder := png.Encoder{CompressionLevel: png.NoCompression}
		err = encoder.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return object{"type": "image", "mimeType": mime, "data": base64.StdEncoding.EncodeToString(b.Bytes())}, answer
}

func TestCodexAttachments(t *testing.T) {
	dir := commandFixture(t, "codex", `
[ "$1 $2" = "exec --cloud" ]
shift 4
case "$1" in
 --env) [ "$2" = fixed ]; shift 2; [ "$#" = 6 ];;
 resume) [ "$2" = saved ]; shift 2; [ "$#" = 4 ];;
 *) exit 11 ;;
esac
i=1
while [ "$1" = --image ]; do
  cmp "$2" "reference-$i"
  printf '%s\n' "$2" >> paths
  i=$((i + 1))
  shift 2
done
[ "$*" = "-- -" ]
cat >prompt
echo '{"type":"thread.started","thread_id":"saved"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	db := filepath.Join(dir, "db.sqlite")
	c := start(t, db, dir, "codex", "--env", "fixed")
	c.newSession()
	pngBlock, _ := imageBlock(t, 32, "image/png")
	jpegBlock, _ := imageBlock(t, 32, "image/jpeg")
	reference := func(i int, b object) {
		data, err := base64.StdEncoding.DecodeString(b["data"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("reference-%d", i)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reference(1, pngBlock)
	reference(2, jpegBlock)
	c.sendBlocks(3, pngBlock, object{"type": "image", "mimeType": "image/png", "data": "PRIVATE_SENTINEL!"})
	c.failure(3, -32602)
	c.sendBlocks(4, object{"type": "image", "mimeType": "image/webp", "data": pngBlock["data"]})
	c.failure(4, -32602)
	c.sendBlocks(5, object{"type": "text", "text": "比较图片\n\n[Attached image \"本机图片.jpg\" is saved at: /private/unavailable.jpg]"}, pngBlock, jpegBlock, object{"type": "resource", "resource": object{"text": "文字附件", "uri": "file:///invisible"}})
	c.expect(5, "OK")
	text, err := os.ReadFile(filepath.Join(dir, "prompt"))
	if err != nil || !bytes.Contains(text, []byte("文字附件")) || bytes.Contains(text, []byte("/private/")) {
		t.Fatal("内嵌资源或本地路径处理错误", err)
	}
	c.close()
	d := start(t, db, dir, "codex", "--env", "fixed")
	history := d.load(c.session)
	if len(history) != 5 || history[1]["content"].(object)["data"] != pngBlock["data"] || history[2]["content"].(object)["data"] != jpegBlock["data"] {
		t.Fatal("图片回放缺失或顺序错误")
	}
	large, _ := imageBlock(t, 1664, "image/png")
	if len(large["data"].(string)) <= 10<<20 {
		t.Fatal("未覆盖 SDK 帧上限")
	}
	reference(1, large)
	d.sendBlocks(3, large)
	d.expect(3, "OK")
	d.close()
	paths, err := os.ReadFile(filepath.Join(dir, "paths"))
	if err != nil || bytes.Count(paths, []byte("\n")) != 3 {
		t.Fatal("实际传入的图片数量异常", err)
	}
	for name := range strings.Lines(string(paths)) {
		if _, err := os.Stat(filepath.Dir(strings.TrimSpace(name))); !os.IsNotExist(err) {
			t.Fatal("回合结束后未清理临时图片目录")
		}
	}
}

func TestThreadFileAttachments(t *testing.T) {
	dir := commandFixture(t, "codex", `
[ "$7" = --image ]
cmp "$8" "$TEST_IMAGE"
cat >prompt
grep -q 'PLAIN_CONTENT' prompt
grep -q 'DOCUMENT_CONTENT' prompt
if grep -q 'userdata/attachments' prompt;then exit 10;fi
echo '{"type":"thread.started","thread_id":"saved"}'
echo '{"type":"item.completed","item":{"id":"a","type":"agent_message","text":"OK"}}'
echo '{"type":"turn.completed"}'
`)
	thread := uuid.NewString()
	t.Setenv("T3CODE_HOME", dir)
	t.Setenv("T3CODE_THREAD_ID", thread)
	root := filepath.Join(dir, "userdata", "attachments")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	destination := func() string { return filepath.Join(root, thread+"-"+uuid.NewString()) }
	plain := destination() + ".md"
	doc := destination() + ".docx"
	photo := destination() + ".jpg"
	b, _ := imageBlock(t, 32, "image/jpeg")
	jpg, err := base64.StdEncoding.DecodeString(b["data"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(photo, jpg, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_IMAGE", photo)
	other := filepath.Join(root, uuid.NewString()+"-"+uuid.NewString()+".txt")
	for path, value := range map[string]string{plain: "PLAIN_CONTENT", doc + "-v38.txt": "DOCUMENT_CONTENT", other: "PRIVATE_SENTINEL"} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link := destination() + ".txt"
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	c := start(t, filepath.Join(dir, "db.sqlite"), dir, "codex", "--env", "fixed")
	c.newSession()
	for i, name := range []string{other, link, "/etc/hosts", doc + " (text extracted to: " + other + ")"} {
		c.prompt(i+3, `[Attached file "a" is saved at: `+name+"]")
		c.failure(i+3, -32602)
	}
	c.prompt(7, fmt.Sprintf("总结\n\n[Attached file \"A.md\" is saved at: %s]\n\n[Attached file \"B.docx\" is saved at: %s (text extracted to: %s-v38.txt)]\n\n[Attached image \"封面.jpg\" is saved at: %s]", plain, doc, doc, photo))
	c.expect(7, "OK")
}

func TestCloudAttachments(t *testing.T) {
	backend := os.Getenv("REMOTE_ACP_LIVE")
	if backend == "" {
		t.Skip("需要本机 Codex Cloud 或 AGY Remote")
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "images.sqlite")
	c := start(t, db, dir, backend)
	c.newSession()
	seen := map[string]bool{}
	ask := func(client *client, formats ...string) []object {
		t.Helper()
		var names []string
		var images []object
		text := "只看这一条消息附带的图片，逐张读出从左到右的四种颜色，每个颜色只写红、绿、蓝、黄中的一个汉字。每张图输出连续四个字，多张图之间用一个半角空格分隔。只回复结果，勿访问其他文件。"
		for i, format := range formats {
			block, want := imageBlock(t, 320, format)
			for seen[want] {
				block, want = imageBlock(t, 320, format)
			}
			seen[want] = true
			images = append(images, block)
			names = append(names, want)
			text += fmt.Sprintf("\n\n[Attached image \"图%d\" is saved at: /local/attachment-%d]", i, i)
		}
		client.sendBlocks(3, append([]object{{"type": "text", "text": text}}, images...)...)
		updates := client.expect(3, strings.Join(names, " "))
		if backend == "agy" && client != c {
			requireNative(t, updates)
		}
		return images
	}
	first := ask(c, "image/png", "image/jpeg")
	id := remote(t, db, c.session)
	c.close()
	d := start(t, db, dir, backend)
	replay := d.load(c.session)
	for i, img := range first {
		if len(replay) <= i+1 || replay[i+1]["content"].(object)["data"] != img["data"] {
			t.Fatal("重启回放图片不一致")
		}
	}
	ask(d, "image/png")
	if remote(t, db, c.session) != id {
		t.Fatal("带图续聊更换了云端会话")
	}
}

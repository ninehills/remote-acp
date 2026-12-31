package tests

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstall(t *testing.T) {
	dir := commandFixture(t, "curl", `
while [ "$#" -gt 0 ]; do
    case "$1" in
        https://github.com/ninehills/remote-acp/releases/latest/download/*) asset=${1##*/} ;;
        -o) shift; output=$1 ;;
    esac
    shift
done
cp "$ASSETS/$asset" "$output"
`)
	t.Setenv("ASSETS", dir)
	bin := filepath.Join(dir, "local bin")
	t.Setenv("REMOTE_ACP_INSTALL_DIR", bin)
	asset := "remote-acp-" + runtime.GOOS + "-" + runtime.GOARCH
	src := filepath.Join(dir, asset)
	exe := filepath.Join(bin, "remote-acp")
	data, err := os.ReadFile(os.Getenv("REMOTE_ACP_TEST_BINARY"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	check := fmt.Sprintf("%x  %s\n", sha256.Sum256(data), asset)
	if err = os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(check), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, err := exec.Command("sh", "../install.sh").CombinedOutput()
		if err != nil || !strings.Contains(string(out), exe) {
			t.Fatalf("安装失败 %v %s", err, out)
		}
	}
	before, err := exec.Command(exe, "--version").Output()
	if err != nil || !strings.HasPrefix(string(before), "remote-acp ") {
		t.Fatalf("安装后的版本 %v %q", err, before)
	}
	if err := os.WriteFile(src, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("sh", "../install.sh").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "SHA-256") {
		t.Fatal("未拒绝损坏的二进制", string(out))
	}
	after, err := exec.Command(exe, "--version").Output()
	if err != nil || string(before) != string(after) {
		t.Fatal("校验失败后原有程序不可用")
	}
	files, err := os.ReadDir(bin)
	if err != nil || len(files) != 1 {
		t.Fatal("安装临时文件未清理", err)
	}
}

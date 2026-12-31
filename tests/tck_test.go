package tests

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const cancelPrompt = "TCK wait for cancel"

func tckArgument(flag string) string {
	if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
		return os.Args[i+1]
	}
	return ""
}

func runTCKCodex() {
	if slices.Equal(os.Args[1:], []string{"debug", "models"}) {
		fmt.Println(`{"models":[{"slug":"tck","display_name":"TCK","visibility":"list"}]}`)
		return
	}
	if len(os.Args) < 5 || !slices.Equal(os.Args[1:4], []string{"exec", "--cloud", "--json"}) {
		os.Exit(2)
	}
	prompt, err := io.ReadAll(os.Stdin)
	if err != nil || len(prompt) == 0 {
		os.Exit(3)
	}
	id := tckArgument("resume")
	if id == "" {
		id = uuid.NewString()
	}
	fmt.Printf(`{"type":"thread.started","thread_id":%q}`+"\n", id)
	fmt.Println(`{"type":"item.completed","item":{"type":"agent_message","id":"1","text":"OK"}}`)
	if strings.Contains(string(prompt), cancelPrompt) {
		time.Sleep(8 * time.Second)
		os.Exit(4)
	}
	fmt.Println(`{"type":"turn.completed"}`)
}

func (p testTerminal) runTCK() {
	id := tckArgument("--conversation")
	if id == "" {
		id = uuid.NewString()
	}
	status := fmt.Sprintf("{\"conversation_id\":%q,\"model\":{\"id\":%q}}\n", id, tckArgument("--model"))
	if err := os.WriteFile(os.Getenv("REMOTE_ACP_STATUS_PIPE"), []byte(status), 0600); err != nil {
		os.Exit(5)
	}
	prompt := p.readPrompt()
	p.report("working", "", "")
	var name string
	if _, err := fmt.Sscanf(prompt, "Create a file named %s", &name); err == nil {
		p.confirmWrite(name)
	}
	p.write(terminalClear + "> prompt\r\n\r\n  OK\r\n\r\n" + terminalInput)
	if !strings.Contains(prompt, cancelPrompt) {
		p.report("done", "", "Task complete")
	}
	_, _ = p.ReadString('\x03')
	p.write("\r\nResume with --remote-agent -c\r\nagy --remote-agent --conversation=" + id + "\r\n")
}

func (p testTerminal) readPrompt() string {
	for n := 1; ; n++ {
		p.expect("\x1b[200~")
		paste, err := p.ReadString('\x1b')
		if err != nil {
			os.Exit(6)
		}
		p.expect("[201~")
		text := strings.TrimSuffix(paste, "\x1b")
		if !strings.HasPrefix(filepath.Base(filepath.Dir(text)), "remote-acp-images-") {
			p.expect("\r")
			return text
		}
		p.write(terminalClear + fmt.Sprintf("  📎 %d media attached\r\n", n) + terminalInput)
	}
}

func (p testTerminal) confirmWrite(name string) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		os.Exit(7)
	}
	p.write(terminalClear + "Create file?\r\n\r\n> 1. Yes\r\n  2. No\r\n\r\n↑/↓ navigate  enter select\r\n")
	p.report("blocked", "permission", "Create "+name+"?")
	key, _ := p.ReadByte()
	if key == '\r' {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			os.Exit(8)
		}
		_, _ = f.WriteString("hello")
		_ = f.Close()
	}
	p.report("working", "", "")
}

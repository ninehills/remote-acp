package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/coder/acp-go-sdk"
)

// SDK 会用新 prompt 取消同一会话的上一个 prompt。等响应写出后再交付下一轮，审批响应和取消通知始终直通。
type wire struct {
	ctx         context.Context
	initialized bool
	initID      json.RawMessage
	in          *io.PipeReader
	toSDK       *io.PipeWriter
	out         io.Writer
	mu          sync.Mutex
	queues      map[string][]frame
	commands    []acp.AvailableCommand
}

type frame struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Result  json.RawMessage `json:"result"`
	Params  struct {
		Session   string          `json:"sessionId"`
		RequestID json.RawMessage `json:"requestId"`
	} `json:"params"`
	line        []byte
	largePrompt []acp.ContentBlock
	cancelled   bool
}

func newWire(ctx context.Context, out io.Writer, commands []acp.AvailableCommand) *wire {
	r, w := io.Pipe()
	return &wire{ctx: ctx, in: r, toSDK: w, out: out, queues: make(map[string][]frame), commands: commands}
}

func (w *wire) read(r io.Reader) {
	defer func() { _ = w.toSDK.Close() }()
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 112<<20) // 80 MiB 图片编码为 Base64 后的大小，另留提示词和协议信封空间。
	for sc.Scan() && w.ctx.Err() == nil {
		line := append(bytes.Clone(sc.Bytes()), '\n')
		if err := w.receive(line); err != nil {
			return
		}
	}
}

func (w *wire) receive(line []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var m frame
	if len(bytes.TrimSpace(line)) == 0 {
		return nil
	}
	if err := json.Unmarshal(line, &m); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return w.respond(nil, nil, acp.NewParseError(nil))
		}
		return w.respond(m.ID, nil, acp.NewInvalidRequest(nil))
	}
	if m.Version != "2.0" || m.Method == "" && m.ID == nil {
		return w.respond(m.ID, nil, acp.NewInvalidRequest(nil))
	}
	if m.ID == nil && (m.Method == acp.AgentMethodInitialize || strings.HasPrefix(m.Method, "session/") && m.Method != acp.AgentMethodSessionCancel) {
		return nil
	}
	if bytes.Equal(m.ID, []byte("null")) && m.Method != "" {
		return w.respond(nil, nil, acp.NewInvalidRequest(nil))
	}
	if !w.initialized && m.ID != nil && strings.HasPrefix(m.Method, "session/") {
		return w.respond(m.ID, nil, acp.NewInvalidRequest("请先调用 initialize"))
	}
	sid := m.Params.Session
	if len(line) >= 10<<20 {
		if m.Method != acp.AgentMethodSessionPrompt || sid == "" || m.ID == nil {
			return w.respond(m.ID, nil, acp.NewInvalidParams("请求过大"))
		}
		// SDK 的单行上限为 10 MiB。大提示词暂存于同一会话的请求队列，仍由 SDK 调度和取消。
		var request struct {
			Params acp.PromptRequest `json:"params"`
		}
		if err := json.Unmarshal(line, &request); err != nil {
			return w.respond(m.ID, nil, acp.NewInvalidParams("附件消息格式错误"))
		}
		m.largePrompt = request.Params.Prompt
		short, err := json.Marshal(map[string]any{"jsonrpc": m.Version, "id": m.ID, "method": m.Method, "params": acp.PromptRequest{SessionId: request.Params.SessionId}})
		if err != nil {
			return err
		}
		line = append(short, '\n')
	}
	switch m.Method {
	case acp.AgentMethodInitialize:
		w.initID = m.ID
	case acp.AgentMethodSessionPrompt, acp.AgentMethodSessionLoad, acp.AgentMethodSessionSetConfigOption:
		if sid != "" {
			if len(w.queues[sid]) > 0 {
				m.line = line
			}
			w.queues[sid] = append(w.queues[sid], m)
			if m.line != nil {
				return nil
			}
		}
	case acp.AgentMethodSessionCancel, "$/cancel_request":
		w.cancelPending(m)
	}
	_, err := w.toSDK.Write(line)
	return err
}

func (w *wire) takePrompt(sid acp.SessionId) []acp.ContentBlock {
	w.mu.Lock()
	defer w.mu.Unlock()
	q := w.queues[string(sid)]
	if len(q) == 0 {
		return nil
	}
	blocks := q[0].largePrompt
	q[0].largePrompt = nil
	return blocks
}

func (w *wire) cancelPending(m frame) {
	for sid, q := range w.queues {
		if m.Method == acp.AgentMethodSessionCancel && sid != m.Params.Session {
			continue
		}
		for i := 1; i < len(q); i++ {
			if q[i].Method != acp.AgentMethodSessionPrompt {
				continue
			}
			if m.Method == "$/cancel_request" && !sameID(q[i].ID, m.Params.RequestID) {
				continue
			}
			q[i].cancelled = true
			q[i].line = nil
			q[i].largePrompt = nil
		}
	}
}

func sameID(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y string
	return len(a) > 0 && a[0] == '"' && len(b) > 0 && b[0] == '"' && json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x == y
}

func (w *wire) respond(id json.RawMessage, result any, rpcErr *acp.RequestError) error {
	msg := map[string]any{"jsonrpc": "2.0", "id": id}
	if rpcErr != nil {
		msg["error"] = rpcErr
	} else {
		msg["result"] = result
	}
	return json.NewEncoder(w.out).Encode(msg)
}

func (w *wire) announce(id acp.SessionId) error {
	update := acp.SessionUpdate{AvailableCommandsUpdate: &acp.SessionAvailableCommandsUpdate{AvailableCommands: w.commands}}
	return json.NewEncoder(w.out).Encode(map[string]any{
		"jsonrpc": "2.0", "method": "session/update",
		"params": acp.SessionNotification{SessionId: id, Update: update},
	})
}

func (w *wire) Write(line []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.out.Write(line)
	if err != nil {
		_ = w.toSDK.CloseWithError(err)
		return n, err
	}
	var m frame
	if json.Unmarshal(line, &m) != nil || m.Method != "" || m.ID == nil {
		return n, err
	}
	if sameID(m.ID, w.initID) {
		w.initialized = m.Result != nil
		w.initID = nil
		return n, err
	}
	if m.Result != nil {
		var result struct {
			Session acp.SessionId `json:"sessionId"`
		}
		if json.Unmarshal(m.Result, &result) == nil && result.Session != "" {
			return n, w.announce(result.Session)
		}
	}
	for sid, q := range w.queues {
		if sameID(m.ID, q[0].ID) {
			return n, w.advance(sid, q, m.Result != nil)
		}
	}
	return n, nil
}

func (w *wire) advance(sid string, q []frame, success bool) error {
	delete(w.queues, sid)
	if success && q[0].Method == acp.AgentMethodSessionLoad {
		if err := w.announce(acp.SessionId(sid)); err != nil {
			return err
		}
	}
	for q = q[1:]; len(q) > 0; q = q[1:] {
		if !q[0].cancelled {
			line := q[0].line
			q[0].line = nil
			w.queues[sid] = q
			_, err := w.toSDK.Write(line)
			return err
		}
		if err := w.respond(q[0].ID, acp.PromptResponse{StopReason: acp.StopReasonCancelled}, nil); err != nil {
			return err
		}
	}
	return nil
}

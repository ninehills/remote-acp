package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/store"
)

var Version = "0.1.0"

type Runner func(context.Context, *Turn, string) error

type server struct {
	db       *store.DB
	conn     *acp.AgentSideConnection
	run      Runner
	commands []acp.AvailableCommand
	mu       sync.Mutex
	stopping bool
	active   sync.WaitGroup
}

func Serve(ctx context.Context, db *store.DB, run Runner) {
	s := &server{db: db, run: run}
	s.commands = s.availableCommands()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	w := newWire(ctx, os.Stdout, s.commands)
	s.conn = acp.NewAgentSideConnection(s, w, w.in)
	s.conn.SetLogger(slog.New(slog.DiscardHandler))
	go w.read(os.Stdin)
	select {
	case <-s.conn.Done():
	case <-ctx.Done():
		_ = w.toSDK.Close()
		<-s.conn.Done()
	}
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.active.Wait()
}

func (s *server) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	caps := acp.SessionCapabilities{List: &acp.SessionListCapabilities{}, Options: &acp.SessionOptionsCapabilities{}}
	return acp.InitializeResponse{
		ProtocolVersion:   acp.ProtocolVersionNumber,
		AgentInfo:         &acp.Implementation{Name: "remote-acp", Version: Version},
		AgentCapabilities: acp.AgentCapabilities{LoadSession: true, SessionCapabilities: caps},
	}, nil
}

func (s *server) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	if !filepath.IsAbs(p.Cwd) {
		return acp.NewSessionResponse{}, acp.NewInvalidParams("cwd 需要绝对路径")
	}
	conf, err := s.config(ctx, store.Session{Remote: s.db.Scope().Remote}, p.ConfigOptions)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	id, err := s.db.New(ctx, p.Cwd, conf.selected, conf.selection())
	return acp.NewSessionResponse{SessionId: id, ConfigOptions: conf.options()}, err
}

func (s *server) ListSessions(ctx context.Context, p acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	if p.Cursor != nil || p.Archived != nil || p.Cwd != nil && !filepath.IsAbs(*p.Cwd) {
		return acp.ListSessionsResponse{}, acp.NewInvalidParams("会话列表只支持按绝对路径筛选")
	}
	sessions, err := s.db.List(ctx, p.Cwd)
	_, label := s.kind()
	for i := range sessions {
		if title := sessions[i].Title; title != nil {
			*title = fmt.Sprintf("%s · %s · %.8s", label, *title, sessions[i].SessionId)
		}
	}
	return acp.ListSessionsResponse{Sessions: sessions}, err
}

func (s *server) LoadSession(ctx context.Context, p acp.LoadSessionRequest) (acp.LoadSessionResponse, error) {
	if !filepath.IsAbs(p.Cwd) {
		return acp.LoadSessionResponse{}, acp.NewInvalidParams("cwd 需要绝对路径")
	}
	session, err := s.db.Get(ctx, p.SessionId)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	conf, err := s.config(ctx, session, p.ConfigOptions)
	if err != nil {
		return acp.LoadSessionResponse{}, err
	}
	if err := s.db.Configure(ctx, session, p.Cwd, conf.selected, conf.selection()); err != nil {
		return acp.LoadSessionResponse{}, err
	}
	err = s.db.Replay(ctx, p.SessionId, func(u acp.SessionUpdate) error {
		return s.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: p.SessionId, Update: u})
	})
	return acp.LoadSessionResponse{ConfigOptions: conf.options()}, err
}

func (s *server) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	cancelled := acp.PromptResponse{StopReason: acp.StopReasonCancelled}
	s.mu.Lock()
	if s.stopping || ctx.Err() != nil {
		s.mu.Unlock()
		return cancelled, nil
	}
	s.active.Add(1)
	s.mu.Unlock()
	defer s.active.Done()
	err := s.prompt(ctx, p)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return cancelled, nil
	}
	if err != nil {
		if _, ok := err.(*acp.RequestError); ok {
			return acp.PromptResponse{}, err
		}
		return acp.PromptResponse{}, acp.NewRequestError(-32603, err.Error(), nil)
	}
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}

func (s *server) prompt(ctx context.Context, p acp.PromptRequest) error {
	session, err := s.db.Get(ctx, p.SessionId)
	if err != nil {
		return err
	}
	prompt, err := promptText(p.Prompt)
	if err != nil {
		return err
	}
	n, err := s.db.Begin(ctx, p.SessionId, p.Prompt)
	if err != nil {
		return err
	}
	t := &Turn{Session: session, Number: n, server: s}
	if name, arg, ok := s.control(p.Prompt); ok {
		return t.control(ctx, name, arg)
	}
	if s.dynamic() {
		if err := t.announceTarget(ctx); err != nil {
			return err
		}
	}
	return s.run(ctx, t, prompt)
}

func promptText(blocks []acp.ContentBlock) (string, error) {
	var parts []string
	for _, b := range blocks {
		switch {
		case b.Text != nil:
			parts = append(parts, b.Text.Text)
		case b.ResourceLink != nil:
			parts = append(parts, fmt.Sprintf("%s <%s>", b.ResourceLink.Name, b.ResourceLink.Uri))
		default:
			return "", acp.NewInvalidParams("仅支持文本和资源链接")
		}
	}
	prompt := strings.Join(parts, "\n")
	if strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, 0) {
		return "", acp.NewInvalidParams("无效的提示词")
	}
	return prompt, nil
}

// SDK 在调用 Cancel 之前已经取消了对应 Prompt 的上下文。
func (*server) Cancel(context.Context, acp.CancelNotification) error { return nil }
func (*server) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, acp.NewInvalidParams("请在官方 CLI 中登录")
}
func (*server) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound(acp.AgentMethodLogout)
}
func (*server) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionDelete)
}
func (*server) CloseSession(context.Context, acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionClose)
}
func (*server) ResumeSession(context.Context, acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	return acp.ResumeSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionResume)
}
func (*server) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionSetMode)
}

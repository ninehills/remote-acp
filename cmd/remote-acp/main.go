package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ninehills/remote-acp/internal/agent"
	"github.com/ninehills/remote-acp/internal/agy"
	"github.com/ninehills/remote-acp/internal/catalog"
	"github.com/ninehills/remote-acp/internal/codex"
	"github.com/ninehills/remote-acp/internal/store"
)

const usage = `用法
  remote-acp codex [--env CLOUD_ENV_ID] [--thread THREAD_ID]
  remote-acp agy [--project PROJECT_NAME] [--conversation CONVERSATION_ID]

两个后端均支持以下选项
  --refresh       刷新并列出云环境或远端项目
  --list-models   刷新并列出模型和思考等级
  --db PATH       指定本地 SQLite 文件，也可设置 REMOTE_ACP_DB

省略固定目标时，在 ACP 客户端的模型菜单或通过 /model、/effort、/env、/project 选择。
通过 stdio 提供 ACP v1 服务，使用 PATH 中已登录的官方 CLI。`

type options struct {
	scope   store.Scope
	path    string
	refresh bool
	models  bool
}

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(os.Stderr, usage)
		return nil
	case "--version":
		fmt.Println("remote-acp", agent.Version)
		return nil
	case "status-line":
		return agy.StatusLine()
	}

	var opts options
	if err := opts.parse(args); err != nil {
		return err
	}
	db, err := store.Open(opts.path, opts.scope)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGPIPE)
	defer cancel()
	err = opts.execute(ctx, db)
	return errors.Join(err, db.Close())
}

func (o *options) parse(args []string) error {
	o.scope.Backend = args[0]
	flags := flag.NewFlagSet("remote-acp "+args[0], flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	flags.StringVar(&o.path, "db", os.Getenv("REMOTE_ACP_DB"), "SQLite 数据库路径")
	flags.BoolVar(&o.refresh, "refresh", false, "刷新目标列表")
	flags.BoolVar(&o.models, "list-models", false, "刷新并列出模型和思考等级")
	switch o.scope.Backend {
	case "agy":
		flags.StringVar(&o.scope.Target, "project", "", "Antigravity 远端项目")
		flags.StringVar(&o.scope.Remote, "conversation", "", "远端会话 ID")
	case "codex":
		flags.StringVar(&o.scope.Target, "env", "", "云端环境 ID")
		flags.StringVar(&o.scope.Remote, "thread", "", "云端线程 ID")
	default:
		return errors.New(usage)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || o.refresh && o.models {
		return errors.New(usage)
	}
	if o.scope.Fixed() && (o.refresh || o.models) {
		return errors.New("刷新列表时请省略固定目标和会话 ID")
	}
	for _, value := range []string{o.scope.Target, o.scope.Remote} {
		if value != "" && !catalog.ValidName(value) {
			return errors.New("目标名称或会话 ID 无效")
		}
	}
	if o.path != "" {
		return nil
	}
	root, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	o.path = filepath.Join(root, "remote-acp", "sessions.sqlite")
	return nil
}

func (o options) execute(ctx context.Context, db *store.DB) error {
	switch {
	case o.models:
		models, err := db.Models(ctx, true)
		if err != nil {
			return err
		}
		for _, m := range models {
			line := m.ID + "\t" + m.Name
			var levels []string
			for _, level := range m.Levels {
				levels = append(levels, level.ID)
			}
			if len(levels) > 0 {
				line += "\t" + strings.Join(levels, ",")
			}
			fmt.Println(line)
		}
	case o.refresh:
		targets, err := db.Refresh(ctx)
		if err != nil {
			return err
		}
		for _, t := range targets {
			fmt.Println(t.Name)
		}
	case o.scope.Backend == "agy":
		backend := agy.New(db)
		defer backend.Close()
		agent.Serve(ctx, db, backend.Run)
	default:
		agent.Serve(ctx, db, codex.Run)
	}
	return nil
}

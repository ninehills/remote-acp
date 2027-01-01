package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/ninehills/remote-acp/internal/catalog"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type Scope struct {
	Backend string
	Target  string
	Remote  string
}

func (s Scope) Fixed() bool { return s.Target != "" || s.Remote != "" }

type DB struct {
	db          *sql.DB
	scope       Scope
	catalogMu   sync.Mutex
	retryModels time.Time
}

type Session struct {
	ID                          acp.SessionId
	Cwd, Target, Remote, Choice string
	LastReply                   time.Time
	catalog.Selection
}

func Open(path string, scope Scope) (*DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	const schema = `
		PRAGMA journal_mode=WAL;
		CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY, backend TEXT NOT NULL, target TEXT NOT NULL,
			remote_id TEXT NOT NULL, cwd TEXT NOT NULL, turns INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL, updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS events (
			seq INTEGER PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id),
			turn INTEGER NOT NULL, payload TEXT NOT NULL
		);
		CREATE INDEX IF NOT EXISTS replay ON events(session_id, seq);
		CREATE TABLE IF NOT EXISTS targets (
			backend TEXT NOT NULL, name TEXT NOT NULL, native_id TEXT NOT NULL,
			PRIMARY KEY(backend, name)
		);
		CREATE TABLE IF NOT EXISTS session_targets (
			session_id TEXT PRIMARY KEY REFERENCES sessions(id),
			name TEXT NOT NULL, native_id TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS model_catalog (
			backend TEXT PRIMARY KEY, content TEXT NOT NULL, updated INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS session_models (
			session_id TEXT PRIMARY KEY REFERENCES sessions(id), model TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS session_efforts (
			session_id TEXT PRIMARY KEY REFERENCES sessions(id), effort TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS agy_bindings (
			session_id TEXT PRIMARY KEY REFERENCES sessions(id),
			remote_id TEXT NOT NULL, cwd TEXT NOT NULL, trust_once INTEGER NOT NULL
		);
	`
	// 多个客户端首次同时启用 WAL 时，SQLite 可能跳过 busy_timeout 直接报告 SQLITE_BUSY。
	until := time.Now().Add(5 * time.Second)
	for {
		_, err = db.Exec(schema)
		if err == nil {
			return &DB{db: db, scope: scope}, nil
		}
		var e *sqlite.Error
		if !errors.As(err, &e) || e.Code() != sqlite3.SQLITE_BUSY || time.Now().After(until) {
			_ = db.Close()
			return nil, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (d *DB) Close() error { return d.db.Close() }

func (d *DB) Scope() Scope { return d.scope }

// agy acp 也接受本地会话 ID。只有远端 CLI 实际确认过的会话和目录才能走原生续聊。
func (d *DB) ConfirmAGY(s Session, trustOnce bool) error {
	_, err := d.db.Exec(`INSERT OR REPLACE INTO agy_bindings(session_id,remote_id,cwd,trust_once)
		VALUES(?,?,?,?)`, s.ID, s.Remote, s.Cwd, trustOnce)
	return err
}

func (d *DB) AGYBinding(ctx context.Context, s Session) (verified, trustOnce bool, err error) {
	if s.Remote == "" {
		return false, false, nil
	}
	err = d.db.QueryRowContext(ctx, `SELECT trust_once FROM agy_bindings
		WHERE session_id=? AND remote_id=? AND cwd=?`, s.ID, s.Remote, s.Cwd).Scan(&trustOnce)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	return err == nil, trustOnce, err
}

func (d *DB) transaction(ctx context.Context, write func(*sql.Tx) error) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := write(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) New(ctx context.Context, cwd string, target catalog.Target, selection catalog.Selection) (acp.SessionId, error) {
	id := acp.SessionId(uuid.NewString())
	now := time.Now().UTC().Format(time.RFC3339Nano)
	err := d.transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO sessions(id,backend,target,remote_id,cwd,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?)`, id, d.scope.Backend, d.scope.Target, d.scope.Remote, cwd, now, now)
		if err != nil {
			return err
		}
		return saveOptions(tx, Session{ID: id, Cwd: cwd}, cwd, target, selection)
	})
	return id, err
}

func (d *DB) Configure(ctx context.Context, session Session, cwd string, target catalog.Target, selection catalog.Selection) error {
	if session.Cwd == cwd && session.Choice == target.Name && session.Selection == selection {
		return nil
	}
	return d.transaction(ctx, func(tx *sql.Tx) error {
		return saveOptions(tx, session, cwd, target, selection)
	})
}

func saveOptions(tx *sql.Tx, session Session, cwd string, target catalog.Target, selection catalog.Selection) error {
	if cwd != session.Cwd {
		if _, err := tx.Exec("UPDATE sessions SET cwd=? WHERE id=?", cwd, session.ID); err != nil {
			return err
		}
	}
	if target.Name != session.Choice {
		if err := choose(tx, session.ID, target); err != nil {
			return err
		}
	}
	if selection.Model != session.Model {
		if _, err := tx.Exec("INSERT OR REPLACE INTO session_models(session_id, model) VALUES(?,?)", session.ID, selection.Model); err != nil {
			return err
		}
	}
	if selection.Effort != session.Effort {
		_, err := tx.Exec("INSERT OR REPLACE INTO session_efforts(session_id, effort) VALUES(?,?)", session.ID, selection.Effort)
		return err
	}
	return nil
}

func (d *DB) Get(ctx context.Context, id acp.SessionId) (Session, error) {
	s := Session{ID: id}
	// Begin 在 CLI 启动前就更新了时间。只有用户输入的失败回合不能算作最近一次回复。
	var replied sql.NullString
	err := d.db.QueryRowContext(ctx, `SELECT s.cwd,s.remote_id,coalesce(t.name,''),coalesce(t.native_id,s.target),coalesce(m.model,''),coalesce(e.effort,''),
		CASE WHEN s.backend='codex' AND s.remote_id<>'' THEN (
			SELECT CASE WHEN json_extract(payload,'$.sessionUpdate')<>'user_message_chunk' THEN s.updated_at END
			FROM events WHERE session_id=s.id ORDER BY seq DESC LIMIT 1
		) END FROM sessions s
		LEFT JOIN session_targets t ON s.id=t.session_id LEFT JOIN session_models m ON s.id=m.session_id
		LEFT JOIN session_efforts e ON s.id=e.session_id
		WHERE s.id=? AND s.backend=? AND s.target=? AND (?='' OR s.remote_id=?)`,
		id, d.scope.Backend, d.scope.Target, d.scope.Remote, d.scope.Remote).Scan(&s.Cwd, &s.Remote, &s.Choice, &s.Target, &s.Model, &s.Effort, &replied)
	if errors.Is(err, sql.ErrNoRows) {
		return s, acp.NewRequestError(-32002, "Session not found", map[string]any{"sessionId": id})
	}
	if replied.Valid {
		s.LastReply, _ = time.Parse(time.RFC3339Nano, replied.String)
	}
	return s, err
}

func (d *DB) List(ctx context.Context, cwd *string) ([]acp.SessionInfo, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT s.id,s.cwd,s.updated_at,nullif(t.name,'') FROM sessions s
		LEFT JOIN session_targets t ON t.session_id=s.id
		WHERE s.backend=? AND s.target=? AND (?='' OR s.remote_id=?)
		AND (? IS NULL OR s.cwd=?) ORDER BY s.updated_at DESC`,
		d.scope.Backend, d.scope.Target, d.scope.Remote, d.scope.Remote, cwd, cwd)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var result []acp.SessionInfo
	for rows.Next() {
		var info acp.SessionInfo
		if err := rows.Scan(&info.SessionId, &info.Cwd, &info.UpdatedAt, &info.Title); err != nil {
			return nil, err
		}
		result = append(result, info)
	}
	return result, rows.Err()
}

func (d *DB) Bind(s Session, remote string) error {
	res, err := d.db.Exec(`UPDATE sessions SET remote_id=? WHERE id=? AND (remote_id='' OR remote_id=?)
		AND coalesce((SELECT name FROM session_targets WHERE session_id=sessions.id),'')=?`, remote, s.ID, remote, s.Choice)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("云端会话 ID 已变化，已停止续聊")
	}
	return nil
}

package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/coder/acp-go-sdk"
	"github.com/ninehills/remote-acp/internal/catalog"
)

func (d *DB) Refresh(ctx context.Context) ([]catalog.Target, error) {
	names, err := catalog.Discover(ctx, d.scope.Backend)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			return nil, errors.New("目标列表存在重名，无法按名称区分，请使用完整 ID")
		}
		seen[name] = true
	}
	err = d.transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("DELETE FROM targets WHERE backend=?", d.scope.Backend); err != nil {
			return err
		}
		for _, name := range names {
			if _, err := tx.Exec("INSERT INTO targets VALUES(?,?,'')", d.scope.Backend, name); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return d.Targets(ctx)
}

func (d *DB) Targets(ctx context.Context) ([]catalog.Target, error) {
	rows, err := d.db.QueryContext(ctx, "SELECT name,native_id FROM targets WHERE backend=? ORDER BY name COLLATE NOCASE", d.scope.Backend)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var targets []catalog.Target
	for rows.Next() {
		var t catalog.Target
		if err := rows.Scan(&t.Name, &t.ID); err != nil {
			return nil, err
		}
		targets = append(targets, t)
	}
	return targets, rows.Err()
}

func choose(tx *sql.Tx, id acp.SessionId, t catalog.Target) error {
	res, err := tx.Exec(`INSERT INTO session_targets(session_id,name,native_id)
		SELECT id,?,? FROM sessions WHERE id=? AND target='' AND remote_id=''
		ON CONFLICT(session_id) DO UPDATE SET name=excluded.name,native_id=excluded.native_id`, t.Name, t.ID, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return acp.NewInvalidParams("本会话已绑定云端目标，请新建对话切换")
	}
	return nil
}

func (d *DB) Resolve(ctx context.Context, s Session, id string) error {
	return d.transaction(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE session_targets SET native_id=? WHERE session_id=? AND name=? AND (native_id='' OR native_id=?)`, id, s.ID, s.Choice, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("云端目标已变更，请重新选择")
		}
		_, err = tx.Exec("UPDATE targets SET native_id=? WHERE backend=? AND name=?", id, d.scope.Backend, s.Choice)
		return err
	})
}

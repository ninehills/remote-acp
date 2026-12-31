package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/coder/acp-go-sdk"
)

func (d *DB) Begin(ctx context.Context, id acp.SessionId, blocks []acp.ContentBlock) (int64, error) {
	var n int64
	err := d.transaction(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`UPDATE sessions SET turns=turns+1, updated_at=? WHERE id=? RETURNING turns`,
			time.Now().UTC().Format(time.RFC3339Nano), id).Scan(&n)
		if err != nil {
			return err
		}
		for _, block := range blocks {
			if err := appendEvent(tx, id, n, acp.UpdateUserMessage(block)); err != nil {
				return err
			}
		}
		return nil
	})
	return n, err
}

func appendEvent(q *sql.Tx, id acp.SessionId, turn int64, u acp.SessionUpdate) error {
	b, err := json.Marshal(u)
	if err != nil {
		return err
	}
	_, err = q.Exec("INSERT INTO events(session_id,turn,payload) VALUES(?,?,?)", id, turn, string(b))
	return err
}

func (d *DB) Append(id acp.SessionId, turn int64, updates ...acp.SessionUpdate) error {
	return d.transaction(context.Background(), func(tx *sql.Tx) error {
		for _, u := range updates {
			if err := appendEvent(tx, id, turn, u); err != nil {
				return err
			}
		}
		return nil
	})
}

func (d *DB) Replay(ctx context.Context, id acp.SessionId, emit func(acp.SessionUpdate) error) error {
	rows, err := d.db.QueryContext(ctx, "SELECT payload FROM events WHERE session_id=? ORDER BY seq", id)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var b []byte
		var u acp.SessionUpdate
		if err := rows.Scan(&b); err != nil {
			return err
		}
		if err := json.Unmarshal(b, &u); err != nil {
			return err
		}
		if err := emit(u); err != nil {
			return err
		}
	}
	return rows.Err()
}

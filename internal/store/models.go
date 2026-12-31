package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/ninehills/remote-acp/internal/catalog"
)

func (d *DB) Models(ctx context.Context, refresh bool) ([]catalog.Model, error) {
	d.catalogMu.Lock()
	defer d.catalogMu.Unlock()
	var cached []catalog.Model
	var content string
	var stamp int64
	err := d.db.QueryRowContext(ctx, "SELECT content,updated FROM model_catalog WHERE backend=?", d.scope.Backend).Scan(&content, &stamp)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		if err = json.Unmarshal([]byte(content), &cached); err != nil {
			return nil, err
		}
	}
	if !refresh && (time.Since(time.Unix(stamp, 0)) < 12*time.Hour || time.Now().Before(d.retryModels)) {
		return cached, nil
	}
	models, err := catalog.Models(ctx, d.scope.Backend)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		d.retryModels = time.Now().Add(time.Minute)
		if refresh {
			return nil, err
		}
		return cached, nil
	}
	data, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}
	_, err = d.db.ExecContext(ctx, "INSERT OR REPLACE INTO model_catalog (backend,content,updated) VALUES (?,?,?)", d.scope.Backend, string(data), time.Now().Unix())
	return models, err
}

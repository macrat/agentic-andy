package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// 共有する値は、シナリオで名前を書く置き場(store)とキーで引く。

// GetValue は値を返す。なければ ok が false。
func (s *Store) GetValue(ctx context.Context, store, key string) (value json.RawMessage, ok bool, err error) {
	var v string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE store = ? AND key = ?`, store, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return json.RawMessage(v), err == nil, err
}

// SetValue は値を置く。同じものは置き換える。
func (s *Store) SetValue(ctx context.Context, store, key string, value json.RawMessage) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO kv (store, key, value, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (store, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		store, key, string(value), now())
	return err
}

// DeleteValue は値を消す。なくてもよい。
func (s *Store) DeleteValue(ctx context.Context, store, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE store = ? AND key = ?`, store, key)
	return err
}

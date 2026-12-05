package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Entry は、タスクや実行をまたいで共有する値の 1 件。Store はシナリオで名前を書く値の置き場。
type Entry struct {
	Store   string
	Key     string
	Value   json.RawMessage
	Updated time.Time
}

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

// Values は値を置き場とキーの順に返す。store が空でなければ、その置き場だけ。
func (s *Store) Values(ctx context.Context, store string) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT store, key, value, updated_at FROM kv WHERE ?1 = '' OR store = ?1 ORDER BY store, key`, store)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var v, t string
		if err := rows.Scan(&e.Store, &e.Key, &v, &t); err != nil {
			return nil, err
		}
		e.Value, e.Updated = json.RawMessage(v), parseTime(t)
		out = append(out, e)
	}
	return out, rows.Err()
}

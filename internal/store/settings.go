package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// Settings は設定の節をすべて返す。
func (s *Store) Settings(ctx context.Context) (map[string]json.RawMessage, error) {
	return s.queryMap(ctx, `SELECT section, body FROM settings`)
}

// PutSettings は設定をすべて置き換える。
func (s *Store) PutSettings(ctx context.Context, settings map[string]json.RawMessage) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM settings`); err != nil {
			return err
		}
		for k, v := range settings {
			if _, err := tx.ExecContext(ctx, `INSERT INTO settings (section, body) VALUES (?, ?)`, k, string(v)); err != nil {
				return err
			}
		}
		return nil
	})
}

// Flag はアプリ全体の切り替えが入っているか。置いていなければ false。
func (s *Store) Flag(ctx context.Context, name string) (bool, error) {
	var v bool
	err := s.db.QueryRowContext(ctx, `SELECT value FROM flags WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v, err
}

// SetFlag はアプリ全体の切り替えを置く。
func (s *Store) SetFlag(ctx context.Context, name string, value bool) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO flags (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, value)
	return err
}

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// StoreGet は共有のデータストアの値を読む。
func (d *DB) StoreGet(key string) (any, bool, error) {
	var s string
	err := d.db.QueryRow(`SELECT value FROM kv WHERE key = ?`, key).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var v any
	return v, true, json.Unmarshal([]byte(s), &v)
}

func (d *DB) StoreSet(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(b), now())
	return err
}

func (d *DB) StoreDelete(key string) error {
	_, err := d.db.Exec(`DELETE FROM kv WHERE key = ?`, key)
	return err
}

func (d *DB) StoreList(prefix string) ([]string, error) {
	return queryStrings(d.db, `SELECT key FROM kv WHERE `+hasPrefix("key")+` ORDER BY key`, len(prefix), prefix)
}

// hasPrefix は、列 col が引数の文字列で始まるかの SQL。引数は、文字列のバイト数と文字列の 2 つ
// (SQLite の substr は文字で数えるので、バイトで比べる)。
func hasPrefix(col string) string {
	return "substr(CAST(" + col + " AS BLOB), 1, ?) = CAST(? AS BLOB)"
}

func queryStrings(db *sql.DB, q string, args ...any) ([]string, error) {
	rows, err := db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SecretRef は秘密情報の名前。値はキーチェーンにだけ置く。
type SecretRef struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
}

func (d *DB) Secrets() ([]SecretRef, error) {
	rows, err := d.db.Query(`SELECT origin, name FROM secrets ORDER BY origin, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecretRef{}
	for rows.Next() {
		var s SecretRef
		if err := rows.Scan(&s.Origin, &s.Name); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (d *DB) AddSecretRef(s SecretRef) error {
	_, err := d.db.Exec(`INSERT OR IGNORE INTO secrets (origin, name) VALUES (?, ?)`, s.Origin, s.Name)
	return err
}

func (d *DB) HasSecretRef(s SecretRef) (bool, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM secrets WHERE origin = ? AND name = ?`, s.Origin, s.Name).Scan(&n)
	return n > 0, err
}

func (d *DB) DeleteSecretRef(s SecretRef) error {
	res, err := d.db.Exec(`DELETE FROM secrets WHERE origin = ? AND name = ?`, s.Origin, s.Name)
	return notFoundIfNone(res, err)
}

// AlwaysApproved は単発実行で「常に承認」した送り先(オリジン)。
func (d *DB) AlwaysApproved() ([]string, error) {
	return queryStrings(d.db, `SELECT dest FROM always_approved ORDER BY dest`)
}

func (d *DB) AddAlwaysApproved(dests ...string) error {
	return d.tx(func(tx *sql.Tx) error {
		for _, dest := range dests {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO always_approved (dest) VALUES (?)`, dest); err != nil {
				return err
			}
		}
		return nil
	})
}

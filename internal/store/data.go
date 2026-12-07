package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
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
	return queryStrings(d.db, `SELECT key FROM kv WHERE substr(key, 1, ?) = ? ORDER BY key`, len(prefix), prefix)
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

// artifactPath はアーティファクトのファイルの場所。name は作業フォルダと同じ規則の相対パス。
func (d *DB) artifactPath(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" ||
		clean == savingDir || strings.HasPrefix(clean, savingDir+"/") {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return clean, nil
}

func (d *DB) artifactRoot() (*os.Root, error) {
	dir := filepath.Join(d.dir, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// savingDir は、保存している途中のアーティファクトを置くフォルダ(アーティファクトの名前には使えない)。
const savingDir = ".saving"

// ArtifactSave はアーティファクトをデータフォルダに保存する。別のファイルに書いてから置き換えるので、
// 書いている途中に読んでも、失敗しても、前のものか新しいもののどちらかになる。
func (d *DB) ArtifactSave(name string, data []byte, taskID string) error {
	name, err := d.artifactPath(name)
	if err != nil {
		return err
	}
	root, err := d.artifactRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(savingDir, 0o700); err != nil {
		return err
	}
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	tmp := savingDir + "/" + rand.Text()
	if err := root.WriteFile(tmp, data, 0o600); err != nil {
		return errors.Join(err, removeIfExists(root, tmp))
	}
	tx, err := d.db.Begin()
	if err != nil {
		return errors.Join(err, removeIfExists(root, tmp))
	}
	_, err = tx.Exec(`INSERT INTO artifacts (name, size, task_id, saved_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET size = excluded.size, task_id = excluded.task_id, saved_at = excluded.saved_at`,
		name, len(data), taskID, now())
	if err == nil {
		err = replace(root, tmp, name)
	}
	if err != nil {
		return errors.Join(err, tx.Rollback(), removeIfExists(root, tmp))
	}
	return tx.Commit()
}

// replace は tmp で name を置き換える。Windows では、name を読んでいる間は置き換えられないので、少し待ってやり直す。
func replace(root *os.Root, tmp, name string) error {
	for i := 0; ; i++ {
		err := root.Rename(tmp, name)
		if err == nil || runtime.GOOS != "windows" || i >= 20 {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// clearSaving は、前に落ちたときに残った、保存している途中のアーティファクトを消す。
func (d *DB) clearSaving() error {
	return os.RemoveAll(filepath.Join(d.dir, "artifacts", savingDir))
}

func removeIfExists(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *DB) ArtifactRead(name string) ([]byte, error) {
	name, err := d.artifactPath(name)
	if err != nil {
		return nil, err
	}
	root, err := d.artifactRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	b, err := root.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("アーティファクト %s がありません", name)
	}
	return b, err
}

func (d *DB) ArtifactList(prefix string) ([]engine.ArtifactInfo, error) {
	rows, err := d.db.Query(`SELECT name, size, saved_at FROM artifacts WHERE substr(name, 1, ?) = ? ORDER BY name`, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []engine.ArtifactInfo{}
	for rows.Next() {
		var a engine.ArtifactInfo
		var at int64
		if err := rows.Scan(&a.Name, &a.Size, &at); err != nil {
			return nil, err
		}
		a.SavedAt = Time(at)
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteArtifactsBefore は t より前に保存したアーティファクトを消す。
func (d *DB) DeleteArtifactsBefore(t time.Time) (int, error) {
	names, err := queryStrings(d.db, `SELECT name FROM artifacts WHERE saved_at < ?`, t.UnixMilli())
	if err != nil || len(names) == 0 {
		return 0, err
	}
	root, err := d.artifactRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	for _, n := range names {
		if err := root.Remove(n); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		if _, err := d.db.Exec(`DELETE FROM artifacts WHERE name = ?`, n); err != nil {
			return 0, err
		}
	}
	return len(names), nil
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

package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// アーティファクトは、データフォルダの artifactsDir にファイルとして置く。名前・大きさ・保存した時刻は
// ファイルそのもの(パス・大きさ・更新時刻)で、ほかに記録を持たない。保存は savingDir に書いてから置き換える。
const (
	artifactsDir = "artifacts"
	savingDir    = "artifacts-saving"
)

// artifactPath はアーティファクトの名前を、データフォルダの中のパスにする。name は作業フォルダと同じ規則の相対パス。
func (d *DB) artifactPath(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return artifactsDir + "/" + clean, nil
}

// dataRoot はデータフォルダ。アーティファクトの読み書きはこの中に限る。
func (d *DB) dataRoot() (*os.Root, error) {
	for _, dir := range []string{artifactsDir, savingDir} {
		if err := os.MkdirAll(filepath.Join(d.dir, dir), 0o700); err != nil {
			return nil, err
		}
	}
	return os.OpenRoot(d.dir)
}

// ArtifactSave はアーティファクトを保存する。同じ名前があれば上書きする。別のファイルに書いてから置き換えるので、
// 書いている途中に読んでも、失敗しても、前のものか新しいもののどちらかになる。
func (d *DB) ArtifactSave(name string, data []byte) error {
	p, err := d.artifactPath(name)
	if err != nil {
		return err
	}
	root, err := d.dataRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(path.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := savingDir + "/" + rand.Text()
	if err := root.WriteFile(tmp, data, 0o600); err != nil {
		return errors.Join(err, removeIfExists(root, tmp))
	}
	d.artifactMu.Lock() // 古いものを消すのと重ねない
	defer d.artifactMu.Unlock()
	if err := replace(root, tmp, p); err != nil {
		return errors.Join(err, removeIfExists(root, tmp))
	}
	return nil
}

// replace は tmp で name を置き換える。Windows では、name を読んでいる間は置き換えられないので、少し待ってやり直す。
func replace(root *os.Root, tmp, name string) error {
	for i := 0; ; i++ {
		err := root.Rename(tmp, name)
		if err == nil || runtime.GOOS != "windows" || !errors.Is(err, fs.ErrPermission) || i >= 20 {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// clearSaving は、前に落ちたときに残った、保存している途中のアーティファクトを消す。
func (d *DB) clearSaving() error {
	return os.RemoveAll(filepath.Join(d.dir, savingDir))
}

func removeIfExists(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *DB) ArtifactRead(name string) ([]byte, error) {
	p, err := d.artifactPath(name)
	if err != nil {
		return nil, err
	}
	root, err := d.dataRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	b, err := root.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("アーティファクト %s がありません", name)
	}
	return b, err
}

// ArtifactList は、名前が prefix で始まるアーティファクトを名前の順に返す。
func (d *DB) ArtifactList(prefix string) ([]engine.ArtifactInfo, error) {
	out := []engine.ArtifactInfo{}
	err := d.walkArtifacts(func(a engine.ArtifactInfo) error {
		if strings.HasPrefix(a.Name, prefix) {
			out = append(out, a)
		}
		return nil
	})
	return out, err
}

// walkArtifacts はアーティファクトを名前の順にたどる。
func (d *DB) walkArtifacts(fn func(engine.ArtifactInfo) error) error {
	root, err := d.dataRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), artifactsDir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		return fn(engine.ArtifactInfo{Name: strings.TrimPrefix(p, artifactsDir+"/"), Size: info.Size(), SavedAt: info.ModTime()})
	})
}

// DeleteArtifactsBefore は t より前に保存したアーティファクトを消す。
func (d *DB) DeleteArtifactsBefore(t time.Time) (int, error) {
	d.artifactMu.Lock()
	defer d.artifactMu.Unlock()
	root, err := d.dataRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	n := 0
	err = d.walkArtifacts(func(a engine.ArtifactInfo) error {
		if !a.SavedAt.Before(t) {
			return nil
		}
		if err := removeIfExists(root, artifactsDir+"/"+a.Name); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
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

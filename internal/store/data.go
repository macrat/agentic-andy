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

// アーティファクトは andy.db の artifacts の表が正で、中身は artifacts/files に、保存のたびに新しい名前の
// ファイルとして置く(置いたファイルは書き換えない)。保存は、ファイルを書いてから表を変えるので、途中で失敗しても
// 落ちても、前のものか新しいもののどちらかになる。表から外れたファイルは sweepArtifacts で消す。
// 前のバージョンのアーティファクトは、file が空で、artifacts の下の名前の場所にある。
const filesDir = "files"

// artifactName はアーティファクトの名前を確かめる。name は作業フォルダと同じ規則の相対パス。
func artifactName(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return clean, nil
}

// artifactFile は、表の行が指す中身のファイルの、artifacts の中のパス。
func artifactFile(name, file string) string {
	if file == "" {
		return name
	}
	return filesDir + "/" + file
}

func (d *DB) artifactRoot() (*os.Root, error) {
	dir := filepath.Join(d.dir, "artifacts", filesDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(filepath.Dir(dir))
}

// ArtifactSave はアーティファクトを保存する。同じ名前があれば置き換える。
func (d *DB) ArtifactSave(name string, data []byte) error {
	name, err := artifactName(name)
	if err != nil {
		return err
	}
	root, err := d.artifactRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	d.artifactMu.Lock() // 使われていないファイルを消すのと重ねない
	defer d.artifactMu.Unlock()
	file := strings.ToLower(rand.Text())
	if err := root.WriteFile(artifactFile(name, file), data, 0o600); err != nil {
		return errors.Join(err, removeIfExists(root, artifactFile(name, file)))
	}
	var old sql.NullString
	err = d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&old)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		_, err = d.db.Exec(`INSERT INTO artifacts (name, size, saved_at, file) VALUES (?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET size = excluded.size, saved_at = excluded.saved_at, file = excluded.file`,
			name, len(data), now(), file)
	}
	if err != nil {
		return errors.Join(err, removeIfExists(root, artifactFile(name, file)))
	}
	if old.Valid {
		// 前の中身はもう使わない。消せなくても(Windows で読んでいる途中など)、次の sweepArtifacts で消す。
		_ = removeIfExists(root, artifactFile(name, old.String))
	}
	return nil
}

func removeIfExists(root *os.Root, name string) error {
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (d *DB) ArtifactRead(name string) ([]byte, error) {
	name, err := artifactName(name)
	if err != nil {
		return nil, err
	}
	root, err := d.artifactRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// 読む前に置き換えられて前の中身が消えたら、新しい中身を読み直す。
	for try := 0; ; try++ {
		var file string
		err := d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&file)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("アーティファクト %s がありません", name)
		}
		if err != nil {
			return nil, err
		}
		b, err := root.ReadFile(artifactFile(name, file))
		if errors.Is(err, os.ErrNotExist) && try < 2 {
			continue
		}
		return b, err
	}
}

// ArtifactList は、名前が prefix で始まるアーティファクトを名前の順に返す。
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
	res, err := d.db.Exec(`DELETE FROM artifacts WHERE saved_at < ?`, t.UnixMilli())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 0 {
		err = d.sweepArtifacts()
	}
	return int(n), err
}

// sweepArtifacts は、表のどの行も指していないファイルと、空になったフォルダを消す。
func (d *DB) sweepArtifacts() error {
	root, err := d.artifactRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	d.artifactMu.Lock()
	defer d.artifactMu.Unlock()
	used := map[string]bool{}
	rows, err := d.db.Query(`SELECT name, file FROM artifacts`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var name, file string
		if err := rows.Scan(&name, &file); err != nil {
			rows.Close()
			return err
		}
		used[artifactFile(name, file)] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var dirs []string
	var errs []error
	err = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if p != "." && p != filesDir {
				dirs = append(dirs, p)
			}
			return nil
		}
		if !used[p] {
			// Windows で読んでいる途中のものは消せない。次に消す。
			if err := removeIfExists(root, p); err != nil && !errors.Is(err, fs.ErrPermission) {
				errs = append(errs, err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- { // 深いものから
		errs = append(errs, removeIfEmpty(root, dirs[i]))
	}
	return errors.Join(errs...)
}

func removeIfEmpty(root *os.Root, dir string) error {
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil || len(entries) > 0 {
		return err
	}
	return removeIfExists(root, dir)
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

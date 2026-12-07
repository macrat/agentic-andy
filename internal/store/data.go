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

// アーティファクトは andy.db の artifacts の表が正。中身は、保存のたびにデータフォルダの contentDir に新しい名前の
// ファイルとして置き(置いたファイルは書き換えない)、行の file で指す。file が空の行の中身は、artifacts/<名前> にある。
// 保存は、ファイルを書いてから行を変えるので、途中で失敗しても落ちても、前のものか新しいもののどちらかになる。
// どの行も指していないファイルは sweepArtifacts で消す。
const contentDir = "artifact-files"

// artifactName はアーティファクトの名前を確かめる。name は作業フォルダと同じ規則の相対パス。
func artifactName(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return clean, nil
}

// artifactRoots は、file が空の行の中身を置く artifacts と、ほかの行の中身を置く contentDir。
type artifactRoots struct{ named, content *os.Root }

func (d *DB) artifactRoots() (*artifactRoots, error) {
	var roots [2]*os.Root
	for i, dir := range []string{"artifacts", contentDir} {
		p := filepath.Join(d.dir, dir)
		if err := os.MkdirAll(p, 0o700); err != nil {
			return nil, err
		}
		r, err := os.OpenRoot(p)
		if err != nil {
			if roots[0] != nil {
				roots[0].Close()
			}
			return nil, err
		}
		roots[i] = r
	}
	return &artifactRoots{named: roots[0], content: roots[1]}, nil
}

func (r *artifactRoots) Close() error { return errors.Join(r.named.Close(), r.content.Close()) }

// of は、行の中身のファイルがある root とその中のパス。
func (r *artifactRoots) of(name, file string) (*os.Root, string) {
	if file == "" {
		return r.named, name
	}
	return r.content, file
}

// ArtifactSave はアーティファクトを保存する。同じ名前があれば置き換える。
func (d *DB) ArtifactSave(name string, data []byte) error {
	name, err := artifactName(name)
	if err != nil {
		return err
	}
	roots, err := d.artifactRoots()
	if err != nil {
		return err
	}
	defer roots.Close()
	d.artifactMu.Lock() // 使われていないファイルを消すのと重ねない
	defer d.artifactMu.Unlock()
	file := strings.ToLower(rand.Text())
	if err := writeSynced(roots.content, file, data); err != nil {
		return errors.Join(err, removeIfExists(roots.content, file))
	}
	var old sql.NullString
	err = d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&old)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		_, err = d.db.Exec(`INSERT INTO artifacts (name, size, saved_at, file) VALUES (?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET size = excluded.size, saved_at = excluded.saved_at, file = excluded.file`,
			name, len(data), now(), file)
	}
	if err != nil {
		return errors.Join(err, removeIfExists(roots.content, file))
	}
	if old.Valid {
		// 前の中身はもう使わない。消せなければ(Windows で読んでいる途中など)、次の sweepArtifacts で消す。
		root, p := roots.of(name, old.String)
		_ = removeIfExists(root, p)
	}
	return nil
}

// writeSynced はファイルを書き、ディスクに届くまで待つ(行を変えたあとに、電源が落ちても中身が残るように)。
func writeSynced(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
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
	roots, err := d.artifactRoots()
	if err != nil {
		return nil, err
	}
	defer roots.Close()
	// 読む前に置き換えられて前の中身が消えたら、新しい中身を読み直す。
	missing := ""
	for {
		var file string
		err := d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&file)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("アーティファクト %s がありません", name)
		}
		if err != nil {
			return nil, err
		}
		root, p := roots.of(name, file)
		b, err := root.ReadFile(p)
		if !errors.Is(err, os.ErrNotExist) {
			return b, err
		}
		if file == missing { // 置き換えられていないのに、中身がない
			return nil, fmt.Errorf("アーティファクト %s の中身のファイルがありません(データフォルダから消されたかもしれません)", name)
		}
		missing = file
	}
}

// ArtifactList は、名前が prefix で始まるアーティファクトを名前の順に返す。
func (d *DB) ArtifactList(prefix string) ([]engine.ArtifactInfo, error) {
	rows, err := d.db.Query(`SELECT name, size, saved_at FROM artifacts WHERE `+hasPrefix("name")+` ORDER BY name`, len(prefix), prefix)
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

// DeleteArtifactsBefore は t より前に保存したアーティファクトを消し、どの行も指していない中身のファイルを片付ける。
func (d *DB) DeleteArtifactsBefore(t time.Time) (int, error) {
	roots, err := d.artifactRoots()
	if err != nil {
		return 0, err
	}
	defer roots.Close()
	d.artifactMu.Lock() // 保存と重ねない
	defer d.artifactMu.Unlock()
	rows, err := d.db.Query(`DELETE FROM artifacts WHERE saved_at < ? RETURNING name, file`, t.UnixMilli())
	if err != nil {
		return 0, err
	}
	var named []string
	n := 0
	for rows.Next() {
		var name, file string
		if err := rows.Scan(&name, &file); err != nil {
			rows.Close()
			return 0, err
		}
		n++
		if file == "" {
			named = append(named, name)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, err
	}
	var errs []error
	// artifacts/<名前> の中身は、消した行のものだけを消す(ファイル名の表し方が OS で変わることがあり、行と突き合わせられないため)。
	for _, name := range named {
		errs = append(errs, inUseLater(removeIfExists(roots.named, name)))
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			errs = append(errs, inUseLater(removeIfEmpty(roots.named, dir)))
		}
	}
	errs = append(errs, d.sweepContent(roots))
	return n, errors.Join(errs...)
}

// sweepContent は、どの行も指していない中身のファイルを消す。
func (d *DB) sweepContent(roots *artifactRoots) error {
	used := map[string]bool{}
	files, err := queryStrings(d.db, `SELECT file FROM artifacts WHERE file != ''`)
	if err != nil {
		return err
	}
	for _, f := range files {
		used[f] = true
	}
	entries, err := fs.ReadDir(roots.content.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if !used[e.Name()] {
			errs = append(errs, inUseLater(roots.content.RemoveAll(e.Name())))
		}
	}
	return errors.Join(errs...)
}

// inUseLater は、Windows でほかのプログラムが開いているために消せなかったエラーを外す(次に消す)。
func inUseLater(err error) error {
	if runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
		return nil
	}
	return err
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

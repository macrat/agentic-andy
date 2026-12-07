package store

import (
	"crypto/rand"
	"database/sql"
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

// アーティファクトは andy.db の artifacts の表が正。中身は、保存のたびにデータフォルダの contentDir に新しい名前の
// ファイルとして置き(置いたファイルは書き換えない)、行の file で指す。保存は、ファイルをディスクに届くまで書いてから
// 行を変えるので、途中で失敗しても電源が落ちても、前のものか新しいもののどちらかになる。
// どの行も指していないファイルは sweepContent で消す。
const contentDir = "artifact-files"

// artifactName はアーティファクトの名前を確かめる。name は作業フォルダと同じ規則の相対パス。
func artifactName(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return clean, nil
}

func (d *DB) contentRoot() (*os.Root, error) {
	p := filepath.Join(d.dir, contentDir)
	if err := os.MkdirAll(p, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(p)
}

// ArtifactSave はアーティファクトを保存する。同じ名前があれば置き換える。
func (d *DB) ArtifactSave(name string, data []byte) error {
	name, err := artifactName(name)
	if err != nil {
		return err
	}
	root, err := d.contentRoot()
	if err != nil {
		return err
	}
	defer root.Close()
	d.artifactMu.Lock() // 使われていないファイルを消すのと重ねない
	defer d.artifactMu.Unlock()
	file, err := writeContent(root, data)
	if err != nil {
		return err
	}
	var old string
	err = d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&old)
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		_, err = d.db.Exec(`INSERT INTO artifacts (name, size, saved_at, file) VALUES (?, ?, ?, ?)
			ON CONFLICT(name) DO UPDATE SET size = excluded.size, saved_at = excluded.saved_at, file = excluded.file`,
			name, len(data), now(), file)
	}
	if err != nil {
		return errors.Join(err, removeIfExists(root, file))
	}
	if old != "" {
		// 前の中身はもう使わない。消せなければ(Windows で読んでいる途中など)、次の sweepContent で消す。
		_ = removeIfExists(root, old)
	}
	return nil
}

// writeContent は中身を新しい名前のファイルに書き、ファイルとその名前がディスクに届くまで待って、名前を返す。
func writeContent(root *os.Root, data []byte) (string, error) {
	file := strings.ToLower(rand.Text())
	f, err := root.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = syncDir(root)
	}
	if err != nil {
		return "", errors.Join(err, removeIfExists(root, file))
	}
	return file, nil
}

// syncDir は、フォルダの中のファイルの作成がディスクに届くまで待つ。
func syncDir(root *os.Root) error {
	if runtime.GOOS == "windows" { // NTFS はフォルダの変更をジャーナルに残し、フォルダは Sync できない
		return nil
	}
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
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
	root, err := d.contentRoot()
	if err != nil {
		return nil, err
	}
	defer root.Close()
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
		b, err := root.ReadFile(file)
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
	root, err := d.contentRoot()
	if err != nil {
		return 0, err
	}
	defer root.Close()
	d.artifactMu.Lock() // 保存と重ねない
	defer d.artifactMu.Unlock()
	res, err := d.db.Exec(`DELETE FROM artifacts WHERE saved_at < ?`, t.UnixMilli())
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), d.sweepContent(root)
}

// sweepContent は、どの行も指していない中身のファイルを消す。
func (d *DB) sweepContent(root *os.Root) error {
	used := map[string]bool{}
	files, err := queryStrings(d.db, `SELECT file FROM artifacts`)
	if err != nil {
		return err
	}
	for _, f := range files {
		used[f] = true
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if used[e.Name()] {
			continue
		}
		err := root.RemoveAll(e.Name())
		if runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
			continue // ほかのプログラムが開いている。次に消す
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// moveNamedArtifacts は、前のバージョンが artifacts/<名前> に置いた中身を contentDir へ移し、artifacts を消す。
// 中身がもうない行は、読めないので消す。
func (d *DB) moveNamedArtifacts() error {
	old := filepath.Join(d.dir, "artifacts")
	names, err := queryStrings(d.db, `SELECT name FROM artifacts WHERE file = ''`)
	if err != nil {
		return err
	}
	if len(names) > 0 {
		if err := d.moveNamed(old, names); err != nil {
			return err
		}
	}
	return os.RemoveAll(old)
}

func (d *DB) moveNamed(old string, names []string) error {
	to, err := d.contentRoot()
	if err != nil {
		return err
	}
	defer to.Close()
	from, err := os.OpenRoot(old)
	if errors.Is(err, os.ErrNotExist) {
		_, err = d.db.Exec(`DELETE FROM artifacts WHERE file = ''`)
		return err
	}
	if err != nil {
		return err
	}
	defer from.Close()
	for _, name := range names {
		if err := d.moveOne(from, to, name); err != nil {
			return fmt.Errorf("アーティファクト %s: %w", name, err)
		}
	}
	return nil
}

func (d *DB) moveOne(from, to *os.Root, name string) error {
	data, err := from.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		_, err = d.db.Exec(`DELETE FROM artifacts WHERE name = ?`, name)
		return err
	}
	if err != nil {
		return err
	}
	file, err := writeContent(to, data)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`UPDATE artifacts SET file = ?, size = ? WHERE name = ?`, file, len(data), name)
	return err
}

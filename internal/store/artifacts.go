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
// ファイルとして置き(置いたファイルは書き換えない)、行の file で指す。file が空の行は前のバージョンで保存したもので、
// 中身は namedDir/<名前> にあり、MoveOldArtifacts で contentDir へ移す。保存は、ファイルをディスクに届くまで書いてから
// 行を変えるので、途中で失敗しても電源が落ちても、前のものか新しいもののどちらかになる。
// どの行も指していないファイルは sweepContent で消す。
const (
	contentDir = "artifact-files"
	namedDir   = "artifacts"
)

// artifactName はアーティファクトの名前を確かめる。name は作業フォルダと同じ規則の相対パス。
func artifactName(name string) (string, error) {
	clean := path.Clean(filepath.ToSlash(name))
	if name == "" || clean == "." || strings.HasSuffix(filepath.ToSlash(name), "/") || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("アーティファクトの名前 %q は使えません", name)
	}
	return clean, nil
}

// openContent は contentDir を開く。まだなければ nil を返す。
func (d *DB) openContent() (*os.Root, error) {
	r, err := os.OpenRoot(filepath.Join(d.dir, contentDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return r, err
}

// makeContent は contentDir を開き、なければ作る。artifactMu を持って呼ぶ。
func (d *DB) makeContent() (*os.Root, error) {
	p := filepath.Join(d.dir, contentDir)
	err := os.Mkdir(p, 0o700)
	if created := err == nil; created || errors.Is(err, os.ErrExist) {
		err = nil
		if created || !d.contentSynced { // 作ったフォルダも電源断で消えないように(前に作ったまま落ちたときのため、開いて最初の一度は必ず)
			err = syncDir(func() (*os.File, error) { return os.Open(d.dir) })
			d.contentSynced = err == nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("アーティファクトのフォルダを作れません: %w", err)
	}
	return os.OpenRoot(p)
}

// ArtifactSave はアーティファクトを保存する。同じ名前があれば置き換える。
func (d *DB) ArtifactSave(name string, data []byte) error {
	name, err := artifactName(name)
	if err != nil {
		return err
	}
	d.artifactMu.Lock() // 使われていないファイルを消すのと重ねない
	defer d.artifactMu.Unlock()
	root, err := d.makeContent()
	if err != nil {
		return err
	}
	defer root.Close()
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
	if err == nil { // ファイルの名前も残るように
		err = syncDir(func() (*os.File, error) { return root.Open(".") })
	}
	if err != nil {
		return "", errors.Join(err, removeIfExists(root, file))
	}
	return file, nil
}

// syncDir は、open で開いたフォルダの中の変更がディスクに届くまで待つ。Windows では何もしない。
func syncDir(open func() (*os.File, error)) error {
	if runtime.GOOS == "windows" { // NTFS はフォルダの変更をジャーナルに残し、フォルダは Sync できない
		return nil
	}
	f, err := open()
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
	// 読む前に置き換えられたり移されたりして前の中身が消えたら、新しい中身を読み直す。
	tried, missing := false, ""
	for range 10 {
		var file string
		err := d.db.QueryRow(`SELECT file FROM artifacts WHERE name = ?`, name).Scan(&file)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("アーティファクト %s がありません", name)
		}
		if err != nil {
			return nil, err
		}
		b, err := d.readContent(name, file)
		if !errors.Is(err, os.ErrNotExist) {
			return b, err
		}
		if tried && file == missing { // 置き換えられていないのに、中身がない
			return nil, fmt.Errorf("アーティファクト %s の中身のファイルがありません(データフォルダから消されたかもしれません)", name)
		}
		tried, missing = true, file
	}
	return nil, fmt.Errorf("アーティファクト %s は、読むあいだに保存し直され続けたため読めませんでした", name)
}

// readContent は行の中身を読む。file が空の行は、前のバージョンが置いた namedDir/<名前> から読む。
func (d *DB) readContent(name, file string) ([]byte, error) {
	dir := contentDir
	if file == "" {
		dir, file = namedDir, name
	}
	root, err := os.OpenRoot(filepath.Join(d.dir, dir))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(file)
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
	return int(n), d.sweepContent()
}

// DeleteArtifacts は名前のアーティファクトを消し、どの行も指していない中身のファイルを片付ける。
func (d *DB) DeleteArtifacts(names []string) error {
	d.artifactMu.Lock() // 保存と重ねない
	defer d.artifactMu.Unlock()
	clean := make([]string, len(names))
	for i, name := range names {
		n, err := artifactName(name)
		if err != nil {
			return err
		}
		clean[i] = n
	}
	list, err := toJSON(clean)
	if err != nil {
		return err
	}
	if _, err := d.db.Exec(`DELETE FROM artifacts WHERE name IN (SELECT value FROM json_each(?))`, list); err != nil {
		return err
	}
	return d.sweepContent()
}

// sweepContent は、どの行も指していない中身のファイルを消す。
func (d *DB) sweepContent() error {
	root, err := d.openContent()
	if root == nil {
		return err
	}
	defer root.Close()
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
		errs = append(errs, inUseLater(root.RemoveAll(e.Name())))
	}
	return errors.Join(errs...)
}

// inUseLater は、Windows でほかのプログラムが開いているために消せなかったエラーを外す(次の片付けで消す)。
func inUseLater(err error) error {
	if runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission) {
		return nil
	}
	return err
}

// MoveOldArtifacts は、前のバージョンが namedDir/<名前> に置いた中身を contentDir へ移し、すべて移したら namedDir を消す。
// 中身がもうない行は、読めないので消す。移せなかった行はそのまま読め、次に呼んだときにまた移す。
func (d *DB) MoveOldArtifacts() error {
	old := filepath.Join(d.dir, namedDir)
	if _, err := os.Stat(old); errors.Is(err, os.ErrNotExist) {
		_, err = d.db.Exec(`DELETE FROM artifacts WHERE file = ''`)
		return err
	} else if err != nil {
		return err
	}
	names, err := queryStrings(d.db, `SELECT name FROM artifacts WHERE file = ''`)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return inUseLater(os.RemoveAll(old))
	}
	d.artifactMu.Lock()
	to, err := d.makeContent()
	d.artifactMu.Unlock()
	if err != nil {
		return err
	}
	defer to.Close()
	from, err := os.OpenRoot(old)
	if err != nil {
		return err
	}
	defer from.Close()
	var errs []error
	for _, name := range names {
		if err := d.moveOne(from, to, name); err != nil {
			errs = append(errs, fmt.Errorf("アーティファクト %s: %w", name, err))
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	// 開いたままのフォルダは、Windows では消せない。
	if err := from.Close(); err != nil {
		return err
	}
	return inUseLater(os.RemoveAll(old))
}

// moveOne は、まだ移していない行の中身を移す。
func (d *DB) moveOne(from, to *os.Root, name string) error {
	d.artifactMu.Lock() // 移した中身を、行を変える前に片付けられないように
	defer d.artifactMu.Unlock()
	data, err := from.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		_, err = d.db.Exec(`DELETE FROM artifacts WHERE name = ? AND file = ''`, name)
		return err
	}
	if err != nil {
		return err
	}
	file, err := writeContent(to, data)
	if err != nil {
		return err
	}
	res, err := d.db.Exec(`UPDATE artifacts SET file = ?, size = ? WHERE name = ? AND file = ''`, file, len(data), name)
	if err != nil {
		return errors.Join(err, removeIfExists(to, file))
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return removeIfExists(to, file) // 移す前に保存し直された
}

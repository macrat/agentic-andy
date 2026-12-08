// Package store は、データフォルダの andy.db(SQLite)に設定・タスク・実行の記録などを保存する。
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// DB はデータフォルダ。andy.db とアーティファクトのファイルを持つ。
type DB struct {
	db  *sql.DB
	dir string
	// Exposed は、権限を変えられないファイルシステムで、andy.db をほかの利用者から読めないようにできなかったエラー。
	Exposed error

	artifactMu    sync.Mutex // アーティファクトの置き換えと、古いものを消すのを重ねない
	contentSynced bool       // contentDir をデータフォルダに残した。artifactMu で守る
}

// ErrNotFound は探したものがないときのエラー。
var ErrNotFound = errors.New("見つかりません")

const schema = `
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL, enabled INTEGER NOT NULL,
	browser_visible INTEGER NOT NULL, active_version INTEGER, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS task_versions (
	task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE, version INTEGER NOT NULL,
	scenario TEXT NOT NULL, triggers TEXT NOT NULL, report TEXT NOT NULL, signature TEXT NOT NULL,
	author TEXT NOT NULL, status TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY (task_id, version));
CREATE TABLE IF NOT EXISTS approvals (
	id TEXT PRIMARY KEY, kind TEXT NOT NULL, task_id TEXT, version INTEGER, payload TEXT NOT NULL,
	status TEXT NOT NULL, created_at INTEGER NOT NULL, decided_at INTEGER);
CREATE TABLE IF NOT EXISTS runs (
	id TEXT PRIMARY KEY, task_id TEXT, version INTEGER, scenario TEXT NOT NULL, trigger TEXT NOT NULL,
	status TEXT NOT NULL, state TEXT, output TEXT, error_step TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '',
	wait_until INTEGER, investigation TEXT, decision TEXT NOT NULL DEFAULT '', browser_visible INTEGER NOT NULL DEFAULT 0,
	work_dir TEXT NOT NULL DEFAULT '', started_at INTEGER NOT NULL, ended_at INTEGER);
CREATE INDEX IF NOT EXISTS runs_task ON runs (task_id, started_at);
CREATE TABLE IF NOT EXISTS run_events (
	run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE, seq INTEGER NOT NULL, task_id TEXT,
	at INTEGER NOT NULL, step TEXT NOT NULL, kind TEXT NOT NULL, message TEXT NOT NULL, data TEXT,
	PRIMARY KEY (run_id, seq));
CREATE INDEX IF NOT EXISTS run_events_limit ON run_events (task_id, step, kind, at);
CREATE TABLE IF NOT EXISTS chat (
	id INTEGER PRIMARY KEY AUTOINCREMENT, at INTEGER NOT NULL, role TEXT NOT NULL, text TEXT NOT NULL,
	card_kind TEXT NOT NULL DEFAULT '', card_ref TEXT NOT NULL DEFAULT '', attachments TEXT);
CREATE INDEX IF NOT EXISTS chat_card ON chat (card_kind, card_ref, at);
CREATE TABLE IF NOT EXISTS coordinator_history (id INTEGER PRIMARY KEY AUTOINCREMENT, message TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS artifacts (name TEXT PRIMARY KEY, size INTEGER NOT NULL, saved_at INTEGER NOT NULL, file TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS folder_seen (task_id TEXT NOT NULL, path TEXT NOT NULL, size INTEGER NOT NULL, mtime INTEGER NOT NULL, PRIMARY KEY (task_id, path));
CREATE TABLE IF NOT EXISTS secrets (origin TEXT NOT NULL, name TEXT NOT NULL, PRIMARY KEY (origin, name));
CREATE TABLE IF NOT EXISTS always_approved (dest TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS secret_requests (id TEXT PRIMARY KEY, origin TEXT NOT NULL, name TEXT NOT NULL, reason TEXT NOT NULL, created_at INTEGER NOT NULL, done_at INTEGER);
`

// Open はデータフォルダ dir の andy.db を開き、なければ作る。
func Open(dir string) (*DB, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "andy.db")
	// 開く前に本人だけのものにする(SQLite は、あとから作る -wal と -shm のファイルを andy.db と同じ権限で作る)。
	// 権限を変えられないファイルシステム(FAT の USB メモリなど)なら、開いたうえで知らせる。
	exposed, err := privateFiles(path)
	if err != nil {
		return nil, err
	}
	// 行を書いたら、電源が落ちても残るまで待つ(macOS ではドライブのキャッシュからも書き出す。送る前の記録や、アーティファクトの前の中身を消すのは、行が残ったあと)。
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=synchronous(FULL)&_pragma=fullfsync(1)&_pragma=checkpoint_fullfsync(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("andy.db を準備できません: %w", err)
	}
	d := &DB{db: db, dir: dir}
	if exposed != nil {
		d.Exposed = fmt.Errorf("andy.db をほかの利用者から読めないようにできません: %w", exposed)
	}
	if err := d.tx(migrate); err != nil {
		db.Close()
		return nil, fmt.Errorf("andy.db を今のバージョンに合わせられません: %w", err)
	}
	return d, nil
}

// privateFiles は andy.db と、前に開いたときの -wal と -shm のファイルを本人だけのものにする。andy.db がなければ作る。
// exposed は本人だけのものにできなかったエラー、err は andy.db を作れなかったエラー。
func privateFiles(path string) (exposed, err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	var errs []error
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := private(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			// 自分のデータフォルダにある、ほかの利用者のファイル(sudo で開いたときの -wal など)は、開いてもほかの利用者から
			// 読めたままなので開かない(フォルダもほかの利用者のもの、たとえば root でマウントした FAT のドライブなら、ファイルシステムのせい)。
			info, serr := os.Stat(p)
			dir, derr := os.Stat(filepath.Dir(p))
			if serr == nil && derr == nil && ownedByOther(info) && !ownedByOther(dir) {
				return nil, fmt.Errorf("%s はほかの利用者のファイルなので、ほかの利用者から読めないようにできません: %w", filepath.Base(p), err)
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...), nil
}

// migrate は、前のバージョンで作った andy.db の表を今の形にする(途中で止まっても、次に開いたときにやり直せるよう一度に)。
func migrate(db *sql.Tx) error {
	cols, err := columns(db, "artifacts")
	if err != nil {
		return err
	}
	if !cols["file"] {
		if _, err := db.Exec(`ALTER TABLE artifacts ADD COLUMN file TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if cols["task_id"] {
		if _, err := db.Exec(`ALTER TABLE artifacts DROP COLUMN task_id`); err != nil {
			return err
		}
	}
	if cols, err = columns(db, "secret_requests"); err != nil {
		return err
	}
	if !cols["done_at"] {
		// 秘密情報がすでにある依頼は、入力済みにする。
		for _, q := range []string{`ALTER TABLE secret_requests ADD COLUMN done_at INTEGER`,
			`UPDATE secret_requests SET done_at = created_at WHERE EXISTS (SELECT 1 FROM secrets s WHERE s.origin = secret_requests.origin AND s.name = secret_requests.name)`} {
			if _, err := db.Exec(q); err != nil {
				return err
			}
		}
	}
	return nil
}

// columns は表 table の列の名前。
func columns(db *sql.Tx, table string) (map[string]bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			return nil, err
		}
		cols[c] = true
	}
	return cols, errors.Join(rows.Err(), rows.Close())
}

// private はファイルを本人だけが読み書きできるようにする。権限を変えられないファイルシステムでも、
// ファイルかそれを入れたフォルダが、もう本人だけのものになっていればよい。
func private(path string) error {
	err := os.Chmod(path, 0o600)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, p := range []string{path, filepath.Dir(path)} {
		if info, serr := os.Stat(p); serr == nil && info.Mode().Perm()&0o077 == 0 {
			return nil
		}
	}
	return err
}

func (d *DB) Close() error { return d.db.Close() }

// NewID はランダムな ID を作る。
func NewID(prefix string) string {
	b := make([]byte, 8)
	rand.Read(b) // crypto/rand.Read はエラーを返さない
	return prefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func now() int64 { return time.Now().UnixMilli() }

// Time は保存した時刻(ミリ秒)を time.Time にする。
func Time(ms int64) time.Time { return time.UnixMilli(ms) }

func toJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func fromJSON[T any](s sql.NullString) (T, error) {
	var v T
	if s.Valid && s.String != "" {
		if err := json.Unmarshal([]byte(s.String), &v); err != nil {
			return v, fmt.Errorf("andy.db の値を読めません: %w", err)
		}
	}
	return v, nil
}

// tx は関数をトランザクションの中で実行する。
func (d *DB) tx(fn func(*sql.Tx) error) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// GetSetting は設定の値を v に読む。なければ v を変えずに false を返す。
func (d *DB) GetSetting(key string, v any) (bool, error) {
	var s string
	err := d.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(s), v)
}

func (d *DB) SetSetting(key string, v any) error {
	s, err := toJSON(v)
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, s)
	return err
}

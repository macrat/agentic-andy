// Package store は、下書き・承認済みのタスク・実行とその記録・経過・失敗の調査・設定・アーティファクトの目録・タスクをまたいで共有する値・コーディネーターとの会話を 1 つの SQLite ファイルに置く。
// 書き込みはトランザクションで行うので、途中で止まっても壊れない。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

var (
	// ErrNotFound は指したものがないこと。
	ErrNotFound = errors.New("ありません")
	// ErrState は実行が思った状態にないこと。
	ErrState = errors.New("実行の状態が合いません")
	// ErrVersion は、承認しようとした下書きが承認画面で見た版から変わっていること。
	ErrVersion = errors.New("下書きが承認画面で見たものから変わっています")
)

// Store は保存先。
type Store struct{ db *sql.DB }

// migrations は順に当てるスキーマの変更。当てた数を user_version に持つ。
var migrations = []string{
	`CREATE TABLE drafts (
		name TEXT PRIMARY KEY,
		body TEXT NOT NULL,
		version TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE tasks (
		name TEXT PRIMARY KEY,
		body TEXT NOT NULL,
		version TEXT NOT NULL,
		enabled INTEGER NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE runs (
		id TEXT PRIMARY KEY,
		task TEXT NOT NULL,
		body TEXT NOT NULL,
		params TEXT NOT NULL,
		state TEXT NOT NULL,
		output TEXT,
		error TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX runs_created_at ON runs (created_at);
	CREATE INDEX runs_state ON runs (state);
	CREATE INDEX runs_task ON runs (task, created_at);
	CREATE TABLE journal (
		run_id TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
		key TEXT NOT NULL,
		value TEXT NOT NULL,
		PRIMARY KEY (run_id, key)
	);
	CREATE TABLE events (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id TEXT NOT NULL REFERENCES runs (id) ON DELETE CASCADE,
		body TEXT NOT NULL
	);
	CREATE INDEX events_run_id ON events (run_id, seq);
	CREATE TABLE settings (
		section TEXT PRIMARY KEY,
		body TEXT NOT NULL
	);`,
	`CREATE INDEX runs_updated_at ON runs (updated_at);
	CREATE TABLE artifacts (
		run_id TEXT NOT NULL,
		task TEXT NOT NULL,
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY (run_id, name)
	);
	CREATE INDEX artifacts_created_at ON artifacts (created_at);
	CREATE INDEX artifacts_task ON artifacts (task, created_at);
	CREATE TABLE kv (
		store TEXT NOT NULL,
		key TEXT NOT NULL,
		value TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY (store, key)
	);`,
	// 保管庫(OS のキーチェーン)は中身を並べられないので、登録した秘密情報のオリジンと名前をここに持つ。値は持たない。
	`CREATE TABLE secrets (
		origin TEXT NOT NULL,
		name TEXT NOT NULL,
		PRIMARY KEY (origin, name)
	);`,
	`CREATE TABLE chat (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		body TEXT NOT NULL
	);`,
	`CREATE TABLE investigations (
		run_id TEXT PRIMARY KEY REFERENCES runs (id) ON DELETE CASCADE,
		key TEXT NOT NULL,
		state TEXT NOT NULL,
		evidence TEXT NOT NULL,
		report TEXT,
		error TEXT NOT NULL,
		repeat_of TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX investigations_key ON investigations (key, state);
	CREATE INDEX investigations_state ON investigations (state);`,
	// trial は試しに動かした実行。flags はアプリ全体の切り替え(スケジューラーの一時停止など)
	`ALTER TABLE runs ADD COLUMN trial INTEGER NOT NULL DEFAULT 0;
	CREATE INDEX runs_task_real ON runs (task, created_at) WHERE NOT trial;
	CREATE TABLE flags (
		name TEXT PRIMARY KEY,
		value INTEGER NOT NULL
	);`,
	`CREATE TABLE watched_files (
		task TEXT NOT NULL,
		path TEXT NOT NULL,
		size INTEGER NOT NULL,
		modified INTEGER NOT NULL,
		PRIMARY KEY (task, path)
	);`,
	// version は始めたタスクの版、automatic は自動の起動で始めた実行、wait_until は待つステップで待っているときの待ち終わる日時
	`ALTER TABLE runs ADD COLUMN version TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN automatic INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE runs ADD COLUMN wait_until TEXT;
	CREATE INDEX runs_task_trial ON runs (task, version, created_at) WHERE trial;`,
	// kind は実行の種類(Kind)。trial と automatic を 1 つにまとめる
	`ALTER TABLE runs ADD COLUMN kind TEXT NOT NULL DEFAULT 'manual';
	UPDATE runs SET kind = CASE WHEN trial THEN 'trial' WHEN automatic THEN 'automatic' ELSE 'manual' END;
	DROP INDEX runs_task_real;
	DROP INDEX runs_task_trial;
	ALTER TABLE runs DROP COLUMN trial;
	ALTER TABLE runs DROP COLUMN automatic;
	CREATE INDEX runs_task_real ON runs (task, created_at) WHERE kind != 'trial';
	CREATE INDEX runs_task_trial ON runs (task, version, created_at) WHERE kind = 'trial';`,
}

// Open は path の SQLite ファイルを開き、スキーマを最新にする。
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 書き込みを 1 本にして、ロックの待ち合いを起こさない
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("このデータは新しい版で作られています(スキーマ %d)", version)
	}
	for i := version; i < len(migrations); i++ {
		err := s.tx(context.Background(), func(tx *sql.Tx) error {
			if _, err := tx.Exec(migrations[i]); err != nil {
				return err
			}
			_, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("スキーマ %d: %w", i+1, err)
		}
	}
	return nil
}

// Close は保存先を閉じる。
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// formatTime は時刻を保存する形にする。文字列のまま大小を比べられる。
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func now() string { return formatTime(time.Now()) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// queryMap は 2 列の行を、1 列目から 2 列目を引く表にする。
func (s *Store) queryMap(ctx context.Context, query string, args ...any) (map[string]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = json.RawMessage(v)
	}
	return out, rows.Err()
}

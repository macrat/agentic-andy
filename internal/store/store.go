// Package store は、下書き・承認済みのタスク・実行とその記録・経過・失敗の調査・設定・アーティファクトの目録・タスクをまたいで共有する値・コーディネーターとの会話を 1 つの SQLite ファイルに置く。
// 書き込みはトランザクションで行うので、途中で止まっても壊れない。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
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

// Document は名前の付いたタスクの JSON。下書きと承認済みのタスクに使う。
type Document struct {
	Name    string
	Body    json.RawMessage
	Version string
	// Enabled は承認済みのタスクが自動で起動するか。下書きでは常に false。
	Enabled bool
	Updated time.Time
}

// Table はタスクの JSON を置く表。
type Table string

const (
	Drafts Table = "drafts"
	Tasks  Table = "tasks"
)

func columns(t Table) string {
	if t == Tasks {
		return `name, body, version, enabled, updated_at`
	}
	return `name, body, version, 0, updated_at`
}

func scanDocument(row interface{ Scan(...any) error }) (Document, error) {
	var d Document
	var body, t string
	err := row.Scan(&d.Name, &body, &d.Version, &d.Enabled, &t)
	d.Body, d.Updated = json.RawMessage(body), parseTime(t)
	return d, err
}

// Document は名前のタスクを返す。
func (s *Store) Document(ctx context.Context, t Table, name string) (Document, error) {
	d, err := scanDocument(s.db.QueryRowContext(ctx, `SELECT `+columns(t)+` FROM `+string(t)+` WHERE name = ?`, name))
	return d, notFound(err)
}

// Documents はタスクを名前の順に返す。
func (s *Store) Documents(ctx context.Context, t Table) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns(t)+` FROM `+string(t)+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Document{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DeleteDocument は名前のタスクを消す。承認済みのタスクなら、見張るファイルの記録も消す。
func (s *Store) DeleteDocument(ctx context.Context, t Table, name string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+string(t)+` WHERE name = ?`, name)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if t == Tasks {
			_, err = tx.ExecContext(ctx, `DELETE FROM watched_files WHERE task = ?`, name)
		}
		return err
	})
}

// PutDraft は下書きを置く。同じ名前の下書きは置き換える。
func (s *Store) PutDraft(ctx context.Context, d Document) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO drafts (name, body, version, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET body = excluded.body, version = excluded.version, updated_at = excluded.updated_at`,
		d.Name, string(d.Body), d.Version, now())
	return err
}

// Approve は version の下書きを承認済みのタスクにする。新しいタスクは有効にし、変更では有効か無効かを保つ。
func (s *Store) Approve(ctx context.Context, name, version string) (Document, error) {
	var d Document
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = scanDocument(tx.QueryRowContext(ctx, `SELECT `+columns(Drafts)+` FROM drafts WHERE name = ?`, name))
		if err != nil {
			return notFound(err)
		}
		if d.Version != version {
			return ErrVersion
		}
		t := now()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO tasks (name, body, version, enabled, updated_at) VALUES (?, ?, ?, 1, ?)
			ON CONFLICT (name) DO UPDATE SET body = excluded.body, version = excluded.version, updated_at = excluded.updated_at`,
			name, string(d.Body), d.Version, t); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT enabled FROM tasks WHERE name = ?`, name).Scan(&d.Enabled); err != nil {
			return err
		}
		d.Updated = parseTime(t)
		_, err = tx.ExecContext(ctx, `DELETE FROM drafts WHERE name = ?`, name)
		return err
	})
	return d, err
}

// SetEnabled は承認済みのタスクを有効か無効にする。
func (s *Store) SetEnabled(ctx context.Context, name string, enabled bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET enabled = ? WHERE name = ?`, enabled, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Run はタスクの 1 回の実行。Body と Params は始めたときのシナリオと引数の写しで、
// タスクが書き換わっても写しのまま続ける。一覧では Body を読まない。
type Run struct {
	ID     string
	Task   string
	Body   json.RawMessage
	Params json.RawMessage
	// Version は始めたタスクの版。
	Version string
	// Trial なら試しに動かした実行(runner.Runner.Trial)。
	Trial bool
	// Automatic なら自動の起動(日時かフォルダの見張り)で始めた実行。
	Automatic bool
	State     State
	// WaitUntil は、待つステップで待っているときの待ち終わる日時。待っていなければゼロ。
	WaitUntil time.Time
	Output    json.RawMessage
	Error     json.RawMessage
	Created   time.Time
	Updated   time.Time
}

// State は実行の状態。
type State string

const (
	Running   State = "running"
	Failed    State = "failed"
	Done      State = "done"
	Cancelled State = "cancelled"
	// Skipped は、失敗したか止めた実行を、続けずに見送ったもの。
	Skipped State = "skipped"
)

// execer は *sql.DB と *sql.Tx の、書き込みに使うところ。
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// CreateRun は実行を running で置く。
func (s *Store) CreateRun(ctx context.Context, r Run) error { return createRun(ctx, s.db, r) }

func createRun(ctx context.Context, db execer, r Run) error {
	t := now()
	_, err := db.ExecContext(ctx,
		`INSERT INTO runs (id, task, version, body, params, trial, automatic, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Task, r.Version, string(r.Body), string(r.Params), r.Trial, r.Automatic, string(Running), t, t)
	return err
}

// Stamp は、ファイルが変わったかを見分ける大きさと更新日時(Unix 時間のナノ秒)。== で比べられる。
type Stamp struct {
	Size     int64
	Modified int64
}

// WatchedFiles は、タスクが見張るファイルのうち、起動を済ませたか見張り始めたときにあったもの。キーはパス。
func (s *Store) WatchedFiles(ctx context.Context, task string) (map[string]Stamp, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path, size, modified FROM watched_files WHERE task = ?`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Stamp{}
	for rows.Next() {
		var path string
		var st Stamp
		if err := rows.Scan(&path, &st.Size, &st.Modified); err != nil {
			return nil, err
		}
		out[path] = st
	}
	return out, rows.Err()
}

// ResetWatchedFiles は、タスクが見張るファイルの記録を files に置き換える。
func (s *Store) ResetWatchedFiles(ctx context.Context, task string, files map[string]Stamp) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM watched_files WHERE task = ?`, task); err != nil {
			return err
		}
		for path, st := range files {
			if err := putWatchedFile(ctx, tx, task, path, st); err != nil {
				return err
			}
		}
		return nil
	})
}

// ForgetWatchedFile は、なくなったファイルの記録を消す。
func (s *Store) ForgetWatchedFile(ctx context.Context, task, path string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM watched_files WHERE task = ? AND path = ?`, task, path)
	return err
}

// CreateWatchedRun は、見張るファイルで起動した実行を置き、そのファイルの起動を済ませたと記録する。
// 同じトランザクションで行うので、止まっても起動を二重にも漏らしもしない。
func (s *Store) CreateWatchedRun(ctx context.Context, r Run, path string, st Stamp) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := createRun(ctx, tx, r); err != nil {
			return err
		}
		return putWatchedFile(ctx, tx, r.Task, path, st)
	})
}

func putWatchedFile(ctx context.Context, db execer, task, path string, st Stamp) error {
	_, err := db.ExecContext(ctx,
		`INSERT INTO watched_files (task, path, size, modified) VALUES (?, ?, ?, ?)
		ON CONFLICT (task, path) DO UPDATE SET size = excluded.size, modified = excluded.modified`,
		task, path, st.Size, st.Modified)
	return err
}

// Transition は、実行が from のどれかの状態のときだけ、to にして出力とエラーを置き換え、待っている日時を消す。
// 同じトランザクションで、会話に発言 chat を足す。実行がなければ ErrNotFound、状態が合わなければ ErrState を返す。
func (s *Store) Transition(ctx context.Context, id string, from []State, to State, output, runErr json.RawMessage, chat ...json.RawMessage) error {
	args := []any{string(to), nullable(output), nullable(runErr), now(), id}
	for _, f := range from {
		args = append(args, string(f))
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE runs SET state = ?, output = ?, error = ?, wait_until = NULL, updated_at = ? WHERE id = ? AND state IN (?`+strings.Repeat(", ?", len(from)-1)+`)`,
			args...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			if _, err := runState(ctx, tx, id); err != nil {
				return err
			}
			return ErrState
		}
		return addChat(ctx, tx, chat...)
	})
}

// SetWaitUntil は、動いている実行が待つステップで待ち終わる日時を置く。ゼロなら待っていないことにする。
func (s *Store) SetWaitUntil(ctx context.Context, id string, until time.Time) error {
	var v any
	if !until.IsZero() {
		v = formatTime(until)
	}
	_, err := s.db.ExecContext(ctx, `UPDATE runs SET wait_until = ? WHERE id = ? AND state = ?`, v, id, string(Running))
	return err
}

func nullable(raw json.RawMessage) any {
	if raw == nil {
		return nil
	}
	return string(raw)
}

// runColumns は scanRun が読む列。body は一覧では読まないので、置き換えられるよう %s にしてある。
const runColumns = `id, task, version, %s, params, trial, automatic, state, output, error, wait_until, created_at, updated_at`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var body, params, state, created, updated string
	var output, runErr, waitUntil sql.NullString
	if err := row.Scan(&r.ID, &r.Task, &r.Version, &body, &params, &r.Trial, &r.Automatic, &state, &output, &runErr, &waitUntil, &created, &updated); err != nil {
		return r, err
	}
	if waitUntil.Valid {
		r.WaitUntil = parseTime(waitUntil.String)
	}
	r.Params, r.State = json.RawMessage(params), State(state)
	if body != "" {
		r.Body = json.RawMessage(body)
	}
	if output.Valid {
		r.Output = json.RawMessage(output.String)
	}
	if runErr.Valid {
		r.Error = json.RawMessage(runErr.String)
	}
	r.Created, r.Updated = parseTime(created), parseTime(updated)
	return r, nil
}

// Run は実行を返す。
func (s *Store) Run(ctx context.Context, id string) (Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx,
		`SELECT `+fmt.Sprintf(runColumns, "body")+` FROM runs WHERE id = ?`, id))
	return r, notFound(err)
}

// RunState は実行の状態だけを返す。
func (s *Store) RunState(ctx context.Context, id string) (State, error) {
	return runState(ctx, s.db, id)
}

func runState(ctx context.Context, q querier, id string) (State, error) {
	var state string
	err := q.QueryRowContext(ctx, `SELECT state FROM runs WHERE id = ?`, id).Scan(&state)
	return State(state), notFound(err)
}

// RunFilter は実行の一覧の絞り込み。
type RunFilter struct {
	// Task が空でなければ、そのタスクの実行だけ。
	Task string
	// States が空でなければ、その状態の実行だけ。
	States []State
	// LatestPerTask なら、タスクごとに最新の実行だけ。試しに動かした実行は数えない。
	LatestPerTask bool
	// Version が空でなければ、その版で始めた実行だけ。
	Version string
	// Trial なら、試しに動かした実行だけ。
	Trial bool
	// Limit がゼロでなければ、新しいほうからその数だけ。
	Limit int
}

// Runs は実行を新しい順に返す。Body は読まない。
func (s *Store) Runs(ctx context.Context, f RunFilter) ([]Run, error) {
	var where []string
	var args []any
	if f.Task != "" {
		where, args = append(where, `task = ?`), append(args, f.Task)
	}
	if len(f.States) > 0 {
		where = append(where, `state IN (?`+strings.Repeat(", ?", len(f.States)-1)+`)`)
		for _, st := range f.States {
			args = append(args, string(st))
		}
	}
	if f.LatestPerTask {
		where = append(where, `NOT trial`,
			`created_at = (SELECT MAX(created_at) FROM runs AS r WHERE r.task = runs.task AND NOT r.trial)`)
	}
	if f.Version != "" {
		where, args = append(where, `version = ?`), append(args, f.Version)
	}
	if f.Trial {
		where = append(where, `trial`)
	}
	query := `SELECT ` + fmt.Sprintf(runColumns, "''") + ` FROM runs`
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC`
	if f.Limit > 0 {
		query += fmt.Sprintf(` LIMIT %d`, f.Limit)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteRun は止まっている実行を、その記録と経過ごと消す。動いていれば ErrState を返す。
func (s *Store) DeleteRun(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM runs WHERE id = ? AND state != ?`, id, string(Running))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, err := s.RunState(ctx, id); err != nil {
		return err
	}
	return ErrState
}

// StoppedBefore は、止まっていて、最後に状態が変わったのが before より前の実行の ID を返す。
func (s *Store) StoppedBefore(ctx context.Context, before time.Time) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE state != ? AND updated_at < ?`,
		string(Running), formatTime(before))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Journal は実行の記録。開いたときにすべて読み、読むのはメモリから、書くのは保存先とメモリの両方に行う。
type Journal struct {
	s       *Store
	run     string
	mu      sync.Mutex
	entries map[string]json.RawMessage
}

// OpenJournal は実行 run の記録を開く。
func (s *Store) OpenJournal(ctx context.Context, run string) (*Journal, error) {
	entries, err := s.queryMap(ctx, `SELECT key, value FROM journal WHERE run_id = ?`, run)
	if err != nil {
		return nil, err
	}
	return &Journal{s: s, run: run, entries: entries}, nil
}

func (j *Journal) Get(key string) (json.RawMessage, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	v, ok := j.entries[key]
	return v, ok, nil
}

func (j *Journal) Put(key string, value json.RawMessage) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.s.db.Exec(
		`INSERT INTO journal (run_id, key, value) VALUES (?, ?, ?) ON CONFLICT (run_id, key) DO UPDATE SET value = excluded.value`,
		j.run, key, string(value)); err != nil {
		return err
	}
	j.entries[key] = value
	return nil
}

// Entries は記録のすべての写しを返す。
func (j *Journal) Entries() map[string]json.RawMessage {
	j.mu.Lock()
	defer j.mu.Unlock()
	return maps.Clone(j.entries)
}

// Event は実行の経過の 1 件。Seq はすべての実行を通した通し番号。
type Event struct {
	Seq  int64
	Run  string
	Task string
	Body json.RawMessage
}

// AddEvent は実行の経過を足し、通し番号を返す。通し番号はすべての実行で 1 つの列。
func (s *Store) AddEvent(ctx context.Context, run string, body json.RawMessage) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (run_id, body) VALUES (?, ?)`, run, string(body))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// LastEventSeq はいちばん新しい経過の通し番号。経過がなければ 0。
func (s *Store) LastEventSeq(ctx context.Context) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&seq)
	return seq, err
}

// Events は通し番号が after より後の経過を古い順に返す。run が空ならすべての実行。
func (s *Store) Events(ctx context.Context, run string, after int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT e.seq, e.run_id, r.task, e.body FROM events e JOIN runs r ON r.id = e.run_id
		WHERE (?1 = '' OR e.run_id = ?1) AND e.seq > ?2 ORDER BY e.seq`, run, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var body string
		if err := rows.Scan(&e.Seq, &e.Run, &e.Task, &body); err != nil {
			return nil, err
		}
		e.Body = json.RawMessage(body)
		out = append(out, e)
	}
	return out, rows.Err()
}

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

// Artifact はアーティファクトの目録の 1 件。実行より長く残るので、実行が消えても残る。
type Artifact struct {
	Run     string
	Task    string
	Name    string
	Size    int64
	Created time.Time
}

// PutArtifact はアーティファクトを目録に載せる。同じ実行の同じ名前は置き換える。
func (s *Store) PutArtifact(ctx context.Context, a Artifact) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO artifacts (run_id, task, name, size, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (run_id, name) DO UPDATE SET size = excluded.size, created_at = excluded.created_at`,
		a.Run, a.Task, a.Name, a.Size, now())
	return err
}

// DeleteArtifact はアーティファクトを目録から外す。なければ ErrNotFound。
func (s *Store) DeleteArtifact(ctx context.Context, run, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM artifacts WHERE run_id = ? AND name = ?`, run, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ArtifactFilter はアーティファクトの一覧の絞り込み。空の項目では絞らない。
type ArtifactFilter struct {
	Run  string
	Task string
	Name string
	// Before が零でなければ、それより前に作ったものだけ。
	Before time.Time
}

// Artifacts はアーティファクトを新しい順に返す。
func (s *Store) Artifacts(ctx context.Context, f ArtifactFilter) ([]Artifact, error) {
	// 索引を使えるよう、絞り込む項目だけを条件にする
	where, args := []string{"1"}, []any{}
	for _, c := range []struct {
		cond string
		v    string
	}{{"run_id = ?", f.Run}, {"task = ?", f.Task}, {"name = ?", f.Name}} {
		if c.v != "" {
			where, args = append(where, c.cond), append(args, c.v)
		}
	}
	if !f.Before.IsZero() {
		where, args = append(where, "created_at < ?"), append(args, formatTime(f.Before))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT run_id, task, name, size, created_at FROM artifacts WHERE `+
		strings.Join(where, " AND ")+` ORDER BY created_at DESC, name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		var a Artifact
		var t string
		if err := rows.Scan(&a.Run, &a.Task, &a.Name, &a.Size, &t); err != nil {
			return nil, err
		}
		a.Created = parseTime(t)
		out = append(out, a)
	}
	return out, rows.Err()
}

// Entry は、タスクや実行をまたいで共有する値の 1 件。Store はシナリオで名前を書く値の置き場。
type Entry struct {
	Store   string
	Key     string
	Value   json.RawMessage
	Updated time.Time
}

// GetValue は値を返す。なければ ok が false。
func (s *Store) GetValue(ctx context.Context, store, key string) (value json.RawMessage, ok bool, err error) {
	var v string
	err = s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE store = ? AND key = ?`, store, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return json.RawMessage(v), err == nil, err
}

// SetValue は値を置く。同じものは置き換える。
func (s *Store) SetValue(ctx context.Context, store, key string, value json.RawMessage) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO kv (store, key, value, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (store, key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		store, key, string(value), now())
	return err
}

// DeleteValue は値を消す。なくてもよい。
func (s *Store) DeleteValue(ctx context.Context, store, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE store = ? AND key = ?`, store, key)
	return err
}

// Values は値を置き場とキーの順に返す。store が空でなければ、その置き場だけ。
func (s *Store) Values(ctx context.Context, store string) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT store, key, value, updated_at FROM kv WHERE ?1 = '' OR store = ?1 ORDER BY store, key`, store)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var v, t string
		if err := rows.Scan(&e.Store, &e.Key, &v, &t); err != nil {
			return nil, err
		}
		e.Value, e.Updated = json.RawMessage(v), parseTime(t)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SecretName は登録した秘密情報のオリジンと名前。値は持たない。
type SecretName struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
}

// SecretNames は登録した秘密情報をオリジンと名前の順に返す。
func (s *Store) SecretNames(ctx context.Context) ([]SecretName, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT origin, name FROM secrets ORDER BY origin, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SecretName{}
	for rows.Next() {
		var n SecretName
		if err := rows.Scan(&n.Origin, &n.Name); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// AddSecretName は秘密情報を登録したことを置く。
func (s *Store) AddSecretName(ctx context.Context, n SecretName) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO secrets (origin, name) VALUES (?, ?)`, n.Origin, n.Name)
	return err
}

// DeleteSecretName は秘密情報を登録したことを消す。
func (s *Store) DeleteSecretName(ctx context.Context, n SecretName) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM secrets WHERE origin = ? AND name = ?`, n.Origin, n.Name)
	return err
}

// Chat はコーディネーターとの会話の発言を古い順に返す。
func (s *Store) Chat(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT body FROM chat ORDER BY seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(body))
	}
	return out, rows.Err()
}

// AddChat は会話に発言を順に足す。すべて足すか、何も足さない。
func (s *Store) AddChat(ctx context.Context, bodies ...json.RawMessage) error {
	return s.tx(ctx, func(tx *sql.Tx) error { return addChat(ctx, tx, bodies...) })
}

func addChat(ctx context.Context, db execer, bodies ...json.RawMessage) error {
	for _, b := range bodies {
		if _, err := db.ExecContext(ctx, `INSERT INTO chat (body) VALUES (?)`, string(b)); err != nil {
			return err
		}
	}
	return nil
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

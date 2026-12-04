// Package store は、下書き・承認済みのシナリオ・実行とその記録・経過・設定を 1 つの SQLite ファイルに置く。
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

// ErrNotFound は指したものがないこと。
var ErrNotFound = errors.New("ありません")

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
	CREATE TABLE scenarios (
		name TEXT PRIMARY KEY,
		body TEXT NOT NULL,
		version TEXT NOT NULL,
		approved_at TEXT NOT NULL
	);
	CREATE TABLE runs (
		id TEXT PRIMARY KEY,
		scenario TEXT NOT NULL,
		body TEXT NOT NULL,
		params TEXT NOT NULL,
		state TEXT NOT NULL,
		output TEXT,
		error TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE INDEX runs_created_at ON runs (created_at);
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

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// Document は名前の付いたシナリオの JSON。
type Document struct {
	Name    string          `json:"name"`
	Body    json.RawMessage `json:"scenario"`
	Version string          `json:"version"`
	Time    time.Time       `json:"updatedAt"`
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// PutDraft は下書きを置く。同じ名前の下書きは置き換える。
func (s *Store) PutDraft(ctx context.Context, d Document) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO drafts (name, body, version, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET body = excluded.body, version = excluded.version, updated_at = excluded.updated_at`,
		d.Name, string(d.Body), d.Version, now())
	return err
}

func (s *Store) document(ctx context.Context, table, name string) (Document, error) {
	var d Document
	var body, t string
	err := s.db.QueryRowContext(ctx, `SELECT name, body, version, `+timeColumn(table)+` FROM `+table+` WHERE name = ?`, name).
		Scan(&d.Name, &body, &d.Version, &t)
	d.Body, d.Time = json.RawMessage(body), parseTime(t)
	return d, notFound(err)
}

func (s *Store) documents(ctx context.Context, table string) ([]Document, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, body, version, `+timeColumn(table)+` FROM `+table+` ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Document{}
	for rows.Next() {
		var d Document
		var body, t string
		if err := rows.Scan(&d.Name, &body, &d.Version, &t); err != nil {
			return nil, err
		}
		d.Body, d.Time = json.RawMessage(body), parseTime(t)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) remove(ctx context.Context, table, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM `+table+` WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func timeColumn(table string) string {
	if table == "scenarios" {
		return "approved_at"
	}
	return "updated_at"
}

func (s *Store) Draft(ctx context.Context, name string) (Document, error) {
	return s.document(ctx, "drafts", name)
}
func (s *Store) Drafts(ctx context.Context) ([]Document, error) { return s.documents(ctx, "drafts") }
func (s *Store) DeleteDraft(ctx context.Context, name string) error {
	return s.remove(ctx, "drafts", name)
}
func (s *Store) Scenario(ctx context.Context, name string) (Document, error) {
	return s.document(ctx, "scenarios", name)
}
func (s *Store) Scenarios(ctx context.Context) ([]Document, error) {
	return s.documents(ctx, "scenarios")
}
func (s *Store) DeleteScenario(ctx context.Context, name string) error {
	return s.remove(ctx, "scenarios", name)
}

// ErrVersion は、承認しようとした下書きが承認画面で見た版から変わっていること。
var ErrVersion = errors.New("下書きが承認画面で見たものから変わっています")

// Approve は version の下書きを承認済みのシナリオにする。
func (s *Store) Approve(ctx context.Context, name, version string) (Document, error) {
	var d Document
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var body, v string
		err := tx.QueryRowContext(ctx, `SELECT body, version FROM drafts WHERE name = ?`, name).Scan(&body, &v)
		if err != nil {
			return notFound(err)
		}
		if v != version {
			return ErrVersion
		}
		t := now()
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO scenarios (name, body, version, approved_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET body = excluded.body, version = excluded.version, approved_at = excluded.approved_at`,
			name, body, v, t); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM drafts WHERE name = ?`, name); err != nil {
			return err
		}
		d = Document{Name: name, Body: json.RawMessage(body), Version: v, Time: parseTime(t)}
		return nil
	})
	return d, err
}

// Run は 1 回の実行。Body と Params は始めたときのシナリオと引数の写しで、シナリオが書き換わっても写しのまま続ける。
type Run struct {
	ID       string          `json:"id"`
	Scenario string          `json:"scenario"`
	Body     json.RawMessage `json:"-"`
	Params   json.RawMessage `json:"params"`
	State    State           `json:"state"`
	Output   json.RawMessage `json:"output,omitempty"`
	Error    json.RawMessage `json:"error,omitempty"`
	Created  time.Time       `json:"createdAt"`
	Updated  time.Time       `json:"updatedAt"`
}

// State は実行の状態。
type State string

const (
	Running   State = "running"
	Failed    State = "failed"
	Done      State = "done"
	Cancelled State = "cancelled"
)

// CreateRun は実行を running で置く。
func (s *Store) CreateRun(ctx context.Context, r Run) error {
	t := now()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO runs (id, scenario, body, params, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Scenario, string(r.Body), string(r.Params), string(Running), t, t)
	return err
}

// FinishRun は実行の状態と、終わったなら出力、失敗したならエラーを置く。
func (s *Store) FinishRun(ctx context.Context, id string, state State, output, runErr json.RawMessage) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE runs SET state = ?, output = ?, error = ?, updated_at = ? WHERE id = ?`,
		string(state), nullable(output), nullable(runErr), now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func nullable(raw json.RawMessage) any {
	if raw == nil {
		return nil
	}
	return string(raw)
}

const runColumns = `id, scenario, body, params, state, output, error, created_at, updated_at`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var body, params, state, created, updated string
	var output, runErr sql.NullString
	if err := row.Scan(&r.ID, &r.Scenario, &body, &params, &state, &output, &runErr, &created, &updated); err != nil {
		return r, err
	}
	r.Body, r.Params, r.State = json.RawMessage(body), json.RawMessage(params), State(state)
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
	r, err := scanRun(s.db.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE id = ?`, id))
	return r, notFound(err)
}

// Runs は実行を新しい順に返す。state が空でなければその状態のものだけ。
func (s *Store) Runs(ctx context.Context, state State) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+runColumns+` FROM runs WHERE ? = '' OR state = ? ORDER BY created_at DESC`, string(state), string(state))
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

// Journal は実行の記録。
type Journal struct {
	s   *Store
	run string
}

// Journal は実行 run の記録を返す。
func (s *Store) Journal(run string) *Journal { return &Journal{s: s, run: run} }

func (j *Journal) Get(key string) (json.RawMessage, bool, error) {
	var value string
	err := j.s.db.QueryRow(`SELECT value FROM journal WHERE run_id = ? AND key = ?`, j.run, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return json.RawMessage(value), err == nil, err
}

func (j *Journal) Put(key string, value json.RawMessage) error {
	_, err := j.s.db.Exec(
		`INSERT INTO journal (run_id, key, value) VALUES (?, ?, ?) ON CONFLICT (run_id, key) DO UPDATE SET value = excluded.value`,
		j.run, key, string(value))
	return err
}

// Entries は記録のすべてを返す。
func (j *Journal) Entries(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := j.s.db.QueryContext(ctx, `SELECT key, value FROM journal WHERE run_id = ?`, j.run)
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

// Event は実行の経過の 1 件。Seq はすべての実行を通した通し番号。
type Event struct {
	Seq  int64           `json:"seq"`
	Body json.RawMessage `json:"event"`
}

// AddEvent は実行の経過を足し、通し番号を返す。
func (s *Store) AddEvent(ctx context.Context, run string, body json.RawMessage) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (run_id, body) VALUES (?, ?)`, run, string(body))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Events は実行の経過のうち、通し番号が after より後のものを順に返す。
func (s *Store) Events(ctx context.Context, run string, after int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, body FROM events WHERE run_id = ? AND seq > ? ORDER BY seq`, run, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var body string
		if err := rows.Scan(&e.Seq, &body); err != nil {
			return nil, err
		}
		e.Body = json.RawMessage(body)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Settings は設定の節をすべて返す。
func (s *Store) Settings(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT section, body FROM settings`)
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

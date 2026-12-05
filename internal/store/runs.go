package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Kind は実行の種類。
type Kind string

const (
	// Manual は人かコーディネーターが頼んで始めた実行。
	Manual Kind = "manual"
	// Trial は承認の前などに試しに動かす実行(runner.Runner.Trial)。
	Trial Kind = "trial"
	// Automatic は自動の起動(日時かフォルダの見張り)で始めた実行。
	Automatic Kind = "automatic"
)

// Run はタスクの 1 回の実行。Body と Params は始めたときのシナリオと引数の写しで、
// タスクが書き換わっても写しのまま続ける。一覧では Body を読まない。
type Run struct {
	ID     string
	Task   string
	Body   json.RawMessage
	Params json.RawMessage
	// Version は始めたタスクの版。
	Version string
	Kind    Kind
	State   State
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
		`INSERT INTO runs (id, task, version, body, params, kind, state, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Task, r.Version, string(r.Body), string(r.Params), string(r.Kind), string(Running), t, t)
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
const runColumns = `id, task, version, %s, params, kind, state, output, error, wait_until, created_at, updated_at`

func scanRun(row interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var body, params, state, created, updated string
	var output, runErr, waitUntil sql.NullString
	if err := row.Scan(&r.ID, &r.Task, &r.Version, &body, &params, &r.Kind, &state, &output, &runErr, &waitUntil, &created, &updated); err != nil {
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
	// Kind が空でなければ、その種類の実行だけ。
	Kind Kind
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
		where = append(where, `kind != 'trial'`,
			`created_at = (SELECT MAX(created_at) FROM runs AS r WHERE r.task = runs.task AND r.kind != 'trial')`)
	}
	if f.Version != "" {
		where, args = append(where, `version = ?`), append(args, f.Version)
	}
	switch f.Kind {
	case "":
	case Manual, Trial, Automatic:
		// 部分インデックス(runs_task_trial など)を使えるよう、値を埋め込む
		where = append(where, `kind = '`+string(f.Kind)+`'`)
	default:
		return nil, fmt.Errorf("知らない実行の種類です: %s", f.Kind)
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

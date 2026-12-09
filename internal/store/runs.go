package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
)

// Run は 1 回の実行。
type Run struct {
	ID             string          `json:"id"`
	TaskID         string          `json:"taskId,omitempty"`
	Version        int             `json:"version,omitempty"`
	Scenario       json.RawMessage `json:"scenario,omitempty"`
	Trigger        json.RawMessage `json:"trigger"`
	Status         string          `json:"status"`
	State          json.RawMessage `json:"-"`
	Output         json.RawMessage `json:"output,omitempty"`
	ErrorStep      string          `json:"errorStep,omitempty"`
	Error          string          `json:"error,omitempty"`
	WaitUntil      *time.Time      `json:"waitUntil,omitempty"`
	Investigation  json.RawMessage `json:"investigation,omitempty"`
	Decision       string          `json:"decision,omitempty"`
	BrowserVisible bool            `json:"-"`
	WorkDir        string          `json:"-"`
	StartedAt      time.Time       `json:"startedAt"`
	EndedAt        *time.Time      `json:"endedAt,omitempty"`
}

// 実行の状態。実行が返した結果(engine.Status)をそのまま記録する。
const (
	RunRunning   = "running"
	RunWaiting   = string(engine.Waiting)
	RunSucceeded = string(engine.Succeeded)
	RunFailed    = string(engine.Failed)
	RunCanceled  = string(engine.Canceled)
)

// Event は実行のステップごとの記録。
type Event struct {
	Seq     int             `json:"seq"`
	At      time.Time       `json:"at"`
	Step    string          `json:"step"`
	Kind    string          `json:"kind"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

const runCols = `id, COALESCE(task_id, ''), COALESCE(version, 0), scenario, trigger, status, state, output, error_step, error,
	wait_until, investigation, decision, browser_visible, work_dir, started_at, ended_at`

// runListCols は一覧の列。大きいシナリオと途中の状態は読まない。
var runListCols = strings.NewReplacer("scenario,", "NULL,", "state,", "NULL,").Replace(runCols)

func scanRun(row interface{ Scan(...any) error }) (*Run, error) {
	var r Run
	var trig string
	var scen, state, out, inv sql.NullString
	var wait, ended sql.NullInt64
	var started int64
	err := row.Scan(&r.ID, &r.TaskID, &r.Version, &scen, &trig, &r.Status, &state, &out, &r.ErrorStep, &r.Error,
		&wait, &inv, &r.Decision, &r.BrowserVisible, &r.WorkDir, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.Trigger = json.RawMessage(trig)
	if scen.Valid {
		r.Scenario = json.RawMessage(scen.String)
	}
	if state.Valid {
		r.State = json.RawMessage(state.String)
	}
	if out.Valid {
		r.Output = json.RawMessage(out.String)
	}
	if inv.Valid {
		r.Investigation = json.RawMessage(inv.String)
	}
	if wait.Valid {
		t := Time(wait.Int64)
		r.WaitUntil = &t
	}
	if ended.Valid {
		t := Time(ended.Int64)
		r.EndedAt = &t
	}
	r.StartedAt = Time(started)
	return &r, nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CreateRun は実行の記録を作る。
func (d *DB) CreateRun(r *Run) error {
	r.StartedAt = time.UnixMilli(now())
	_, err := d.db.Exec(`INSERT INTO runs (id, task_id, version, scenario, trigger, status, browser_visible, work_dir, started_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, nullStr(r.TaskID), r.Version, string(r.Scenario), string(r.Trigger), r.Status, r.BrowserVisible, r.WorkDir, r.StartedAt.UnixMilli())
	return err
}

func (d *DB) Run(id string) (*Run, error) {
	return scanRun(d.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE id = ?`, id))
}

// Runs は実行の一覧を新しい順に返す(シナリオと途中の状態は省く)。taskID が空ならすべて。
func (d *DB) Runs(taskID string, limit int) ([]*Run, error) {
	q := `SELECT ` + runListCols + ` FROM runs`
	var args []any
	if taskID != "" {
		q += ` WHERE task_id = ?`
		args = append(args, taskID)
	}
	q += ` ORDER BY started_at DESC LIMIT ?`
	args = append(args, limit)
	return d.queryRuns(q, args...)
}

// RunsByStatus は状態ごとの実行の一覧。
func (d *DB) RunsByStatus(status string) ([]*Run, error) {
	return d.queryRuns(`SELECT `+runCols+` FROM runs WHERE status = ? ORDER BY started_at`, status)
}

// OpenRuns はタスクの終わっていない実行(シナリオと途中の状態は省く)。taskID が空ならすべてのタスクの。
func (d *DB) OpenRuns(taskID string) ([]*Run, error) {
	if taskID == "" {
		return d.queryRuns(`SELECT ` + runListCols + ` FROM runs WHERE task_id IS NOT NULL AND ended_at IS NULL ORDER BY started_at`)
	}
	return d.queryRuns(`SELECT `+runListCols+` FROM runs WHERE task_id = ? AND ended_at IS NULL ORDER BY started_at`, taskID)
}

func (d *DB) queryRuns(q string, args ...any) ([]*Run, error) {
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveState は実行の途中の状態を保存する。
func (d *DB) SaveState(id string, state []byte) error {
	_, err := d.db.Exec(`UPDATE runs SET state = ? WHERE id = ?`, string(state), id)
	return err
}

// Ended は、実行がもう続かないか。タスクの失敗は、利用者が対応を決めるまで続く(修正すれば再開する)。
func (r *Run) Ended() bool {
	return r.Status == RunSucceeded || r.Status == RunCanceled || (r.Status == RunFailed && r.TaskID == "")
}

// UpdateRun は実行の結果と状態を保存する(State が空なら状態はそのまま)。終わったなら終了時刻も入れる。
// 動き始めた実行と、前と違うエラーで失敗した実行は、前の失敗の調べた結果を消す(新しい失敗を調べ直す)。
func (d *DB) UpdateRun(r *Run) error {
	var ended, wait any
	if r.Ended() {
		ended = now()
	}
	if r.WaitUntil != nil {
		wait = r.WaitUntil.UnixMilli()
	}
	var out any
	if r.Output != nil {
		out = string(r.Output)
	}
	if r.Status == RunRunning {
		r.Investigation = nil
	}
	var state, scen any // 一覧で読んだ実行は状態とシナリオを持たないので、そのときは書き換えない
	if len(r.State) > 0 {
		state = string(r.State)
	}
	if len(r.Scenario) > 0 {
		scen = string(r.Scenario)
	}
	// SET の右辺の列は、書き換える前の値。シナリオと状態は一緒に書く(直したシナリオと、それに合わせた状態)。
	_, err := d.db.Exec(`UPDATE runs SET
		investigation = CASE WHEN ?1 = ?2 OR (?1 = ?3 AND (error_step IS NOT ?4 OR error IS NOT ?5)) THEN NULL ELSE investigation END,
		status = ?1, output = ?6, error_step = ?4, error = ?5, wait_until = ?7, ended_at = ?8, version = ?9, scenario = COALESCE(?10, scenario), decision = ?11,
		state = COALESCE(?13, state)
		WHERE id = ?12`,
		r.Status, RunRunning, RunFailed, r.ErrorStep, r.Error, out, wait, ended, r.Version, scen, r.Decision, r.ID, state)
	return err
}

// SetInvestigation は、失敗した実行 r の調べた結果を残す。調べている間に実行が再開した(またはもう調べた結果がある・
// 利用者が失敗カードで決めた)なら、残さずに偽を返す(前の失敗の結果で、今の状態を上書きしない)。
func (d *DB) SetInvestigation(r *Run, v any) (bool, error) {
	s, err := toJSON(v)
	if err != nil {
		return false, err
	}
	n, err := affected(d.db.Exec(`UPDATE runs SET investigation = ? WHERE id = ? AND status = ? AND error_step = ? AND error = ? AND investigation IS NULL AND decision = ''`,
		s, r.ID, RunFailed, r.ErrorStep, r.Error))
	return n > 0, err
}

// ClearInvestigation は、実行の調べた結果を消す(読めない結果を調べ直すとき)。
func (d *DB) ClearInvestigation(id string) error {
	_, err := d.db.Exec(`UPDATE runs SET investigation = NULL WHERE id = ?`, id)
	return err
}

// AddEvent は実行の記録を足す。
func (d *DB) AddEvent(runID, taskID string, e Event) error {
	_, err := d.db.Exec(`INSERT INTO run_events (run_id, seq, task_id, at, step, kind, message, data)
		VALUES (?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM run_events WHERE run_id = ?), ?, ?, ?, ?, ?, ?)`,
		runID, runID, nullStr(taskID), now(), e.Step, e.Kind, e.Message, nullStr(string(e.Data)))
	return err
}

// Events は実行の記録のうち、番号が after より後のものを返す。
func (d *DB) Events(runID string, after int) ([]Event, error) {
	rows, err := d.db.Query(`SELECT seq, at, step, kind, message, data FROM run_events WHERE run_id = ? AND seq > ? ORDER BY seq`, runID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var at int64
		var data sql.NullString
		if err := rows.Scan(&e.Seq, &at, &e.Step, &e.Kind, &e.Message, &data); err != nil {
			return nil, err
		}
		e.At = Time(at)
		if data.Valid {
			e.Data = json.RawMessage(data.String)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountOps は、ステップ step の操作を since 以降に実行した回数。taskID があればそのタスクのすべての実行で、なければ runID の実行の中で数える。
func (d *DB) CountOps(taskID, runID, step string, since time.Time) (int, error) {
	q, key := `SELECT COUNT(*) FROM run_events WHERE task_id = ? AND step = ? AND kind = ? AND at >= ?`, taskID
	if taskID == "" {
		q, key = `SELECT COUNT(*) FROM run_events WHERE run_id = ? AND step = ? AND kind = ? AND at >= ?`, runID
	}
	var n int
	err := d.db.QueryRow(q, key, step, engine.EventOp, since.UnixMilli()).Scan(&n)
	return n, err
}

// DeleteRunsBefore は、t より前に終わった実行の記録を消す。
func (d *DB) DeleteRunsBefore(t time.Time) (int64, error) {
	return affected(d.db.Exec(`DELETE FROM runs WHERE ended_at IS NOT NULL AND ended_at < ?`, t.UnixMilli()))
}

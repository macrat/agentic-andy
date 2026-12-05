package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Investigation は失敗した実行の調査。
type Investigation struct {
	Run  string
	Task string
	// Key は同じ失敗を見分けるキー。同じキーの調査が済んでいれば、調べ直さずにその結果を使う。
	Key   string
	State InvestigationState
	// Evidence は失敗したときに集めた材料。実行が消えるまで残すので、再起動しても同じ材料で調べ直せる。
	Evidence json.RawMessage
	// Report は調査の結果。State が InvestigationDone のときだけある。
	Report json.RawMessage
	// Error は調査そのものが失敗した理由。
	Error string
	// RepeatOf は、同じ失敗を前に調べた実行。結果はその写し。
	RepeatOf string
	Created  time.Time
	Updated  time.Time
}

// InvestigationState は調査の状態。
type InvestigationState string

const (
	InvestigationPending InvestigationState = "pending"
	InvestigationDone    InvestigationState = "done"
	InvestigationFailed  InvestigationState = "failed"
)

const investigationColumns = `run_id, task, key, state, evidence, report, error, repeat_of, created_at, updated_at`

func scanInvestigation(row interface{ Scan(...any) error }) (Investigation, error) {
	var v Investigation
	var state, evidence, created, updated string
	var report sql.NullString
	if err := row.Scan(&v.Run, &v.Task, &v.Key, &state, &evidence, &report, &v.Error, &v.RepeatOf, &created, &updated); err != nil {
		return v, notFound(err)
	}
	v.State, v.Evidence = InvestigationState(state), json.RawMessage(evidence)
	if report.Valid {
		v.Report = json.RawMessage(report.String)
	}
	v.Created, v.Updated = parseTime(created), parseTime(updated)
	return v, nil
}

// StartInvestigation は失敗した実行の調査を置く。同じキーの済んだ調査があれば、その結果を写して済んだことにし、
// 写した調査を返す(その実行の前の調査なら、そのまま返す)。なければ pending で置き、nil を返す。
// 実行に前の調査があれば置き換える。
func (s *Store) StartInvestigation(ctx context.Context, v Investigation) (*Investigation, error) {
	var repeat *Investigation
	err := s.tx(ctx, func(tx *sql.Tx) error {
		prev, err := scanInvestigation(tx.QueryRowContext(ctx,
			`SELECT `+investigationColumns+` FROM investigations WHERE key = ? AND state = ? ORDER BY run_id = ? DESC, created_at LIMIT 1`,
			v.Key, string(InvestigationDone), v.Run))
		switch {
		case err == nil && prev.Run == v.Run:
			// 続きから動かした実行が、前と同じように失敗した
			repeat = &prev
			return nil
		case err == nil:
			v.State, v.Report, v.Error = InvestigationDone, prev.Report, ""
			v.RepeatOf = prev.Run
			if prev.RepeatOf != "" {
				v.RepeatOf = prev.RepeatOf
			}
			repeat = &v
		case errors.Is(err, ErrNotFound):
			v.State, v.Report, v.Error, v.RepeatOf = InvestigationPending, nil, "", ""
		default:
			return err
		}
		t := now()
		_, err = tx.ExecContext(ctx,
			`INSERT INTO investigations (`+investigationColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (run_id) DO UPDATE SET task = excluded.task, key = excluded.key, state = excluded.state,
			evidence = excluded.evidence, report = excluded.report, error = excluded.error, repeat_of = excluded.repeat_of,
			created_at = excluded.created_at, updated_at = excluded.updated_at`,
			v.Run, v.Task, v.Key, string(v.State), string(v.Evidence), nullable(v.Report), v.Error, v.RepeatOf, t, t)
		v.Created, v.Updated = parseTime(t), parseTime(t)
		return err
	})
	return repeat, err
}

// FinishInvestigation は pending の調査を、結果か失敗の理由で終える。pending でなければ ErrState を返す。
func (s *Store) FinishInvestigation(ctx context.Context, run string, report json.RawMessage, reason string) error {
	state := InvestigationDone
	if report == nil {
		state = InvestigationFailed
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE investigations SET state = ?, report = ?, error = ?, updated_at = ? WHERE run_id = ? AND state = ?`,
		string(state), nullable(report), reason, now(), run, string(InvestigationPending))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, err := s.Investigation(ctx, run); err != nil {
		return err
	}
	return ErrState
}

// Investigation は実行の調査を返す。
func (s *Store) Investigation(ctx context.Context, run string) (Investigation, error) {
	return scanInvestigation(s.db.QueryRowContext(ctx, `SELECT `+investigationColumns+` FROM investigations WHERE run_id = ?`, run))
}

// PendingInvestigations は終わっていない調査の実行を古い順に返す。
func (s *Store) PendingInvestigations(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id FROM investigations WHERE state = ? ORDER BY created_at`, string(InvestigationPending))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RetryInvestigation は終わった調査を、集めた材料のまま pending に戻す。pending なら ErrState を返す。
func (s *Store) RetryInvestigation(ctx context.Context, run string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE investigations SET state = ?, report = NULL, error = '', repeat_of = '', updated_at = ? WHERE run_id = ? AND state != ?`,
		string(InvestigationPending), now(), run, string(InvestigationPending))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, err := s.Investigation(ctx, run); err != nil {
		return err
	}
	return ErrState
}

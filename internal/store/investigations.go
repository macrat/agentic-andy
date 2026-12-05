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
	Run string
	// Task は実行のタスク。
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

// Announce は、終わった調査を、コーディネーターとの会話に足す発言にする。
// 調査を終えたことと発言は同じトランザクションで保存するので、知らせが落ちることも重なることもない。
type Announce func(Investigation) (json.RawMessage, error)

const selectInvestigation = `SELECT i.run_id, r.task, i.key, i.state, i.evidence, i.report, i.error, i.repeat_of, i.created_at, i.updated_at
	FROM investigations i JOIN runs r ON r.id = i.run_id`

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func investigation(ctx context.Context, q querier, where string, args ...any) (Investigation, error) {
	var v Investigation
	var state, evidence, created, updated string
	var report sql.NullString
	err := q.QueryRowContext(ctx, selectInvestigation+` WHERE `+where, args...).
		Scan(&v.Run, &v.Task, &v.Key, &state, &evidence, &report, &v.Error, &v.RepeatOf, &created, &updated)
	if err != nil {
		return v, notFound(err)
	}
	v.State, v.Evidence = InvestigationState(state), json.RawMessage(evidence)
	if report.Valid {
		v.Report = json.RawMessage(report.String)
	}
	v.Created, v.Updated = parseTime(created), parseTime(updated)
	return v, nil
}

// announce は実行の調査を発言にして会話に足す。
func announce(ctx context.Context, tx *sql.Tx, run string, f Announce) error {
	if f == nil {
		return nil
	}
	v, err := investigation(ctx, tx, `i.run_id = ?`, run)
	if err != nil {
		return err
	}
	body, err := f(v)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO chat (body) VALUES (?)`, string(body))
	return err
}

// HasDoneInvestigation は、キーの済んだ調査があるかを返す。
func (s *Store) HasDoneInvestigation(ctx context.Context, key string) (bool, error) {
	_, err := investigation(ctx, s.db, `i.key = ? AND i.state = ? LIMIT 1`, key, string(InvestigationDone))
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// StartInvestigation は失敗した実行の調査を pending で置く。実行に前の調査があれば置き換える。
// ただし同じキーの済んだ調査があれば、その結果を使って済んだことにし(その実行の前の調査ならそのまま残し)、
// 知らせて repeated を返す。
func (s *Store) StartInvestigation(ctx context.Context, v Investigation, f Announce) (repeated bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		prev, err := investigation(ctx, tx, `i.key = ? AND i.state = ? ORDER BY i.run_id = ? DESC, i.created_at LIMIT 1`,
			v.Key, string(InvestigationDone), v.Run)
		switch {
		case err == nil && prev.Run == v.Run:
			// 続きから動かした実行が、前と同じように失敗した
			repeated = true
			return announce(ctx, tx, v.Run, f)
		case err == nil:
			repeated = true
			v.State, v.Report, v.Error, v.RepeatOf = InvestigationDone, prev.Report, "", prev.Run
			if prev.RepeatOf != "" {
				v.RepeatOf = prev.RepeatOf
			}
		case errors.Is(err, ErrNotFound):
			v.State, v.Report, v.Error, v.RepeatOf = InvestigationPending, nil, "", ""
		default:
			return err
		}
		t := now()
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO investigations (run_id, key, state, evidence, report, error, repeat_of, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			v.Run, v.Key, string(v.State), string(v.Evidence), nullable(v.Report), v.Error, v.RepeatOf, t, t); err != nil {
			return err
		}
		if repeated {
			return announce(ctx, tx, v.Run, f)
		}
		return nil
	})
	return repeated, err
}

// FinishInvestigation は pending の調査を、結果(report)か失敗の理由(reason)で終えて知らせる。pending でなければ ErrState を返す。
func (s *Store) FinishInvestigation(ctx context.Context, run string, report json.RawMessage, reason string, f Announce) error {
	state := InvestigationDone
	if report == nil {
		state = InvestigationFailed
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE investigations SET state = ?, report = ?, error = ?, updated_at = ? WHERE run_id = ? AND state = ?`,
			string(state), nullable(report), reason, now(), run, string(InvestigationPending))
		if err := one(ctx, tx, res, err, run); err != nil {
			return err
		}
		return announce(ctx, tx, run, f)
	})
}

// RetryInvestigation は終わった調査を、集めた材料のまま pending に戻す。pending なら ErrState を返す。
func (s *Store) RetryInvestigation(ctx context.Context, run string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE investigations SET state = ?, report = NULL, error = '', repeat_of = '', updated_at = ? WHERE run_id = ? AND state != ?`,
		string(InvestigationPending), now(), run, string(InvestigationPending))
	return one(ctx, s.db, res, err, run)
}

// one は、実行の調査を 1 つ書き換えたかを確かめる。書き換えていなければ、調査がないなら ErrNotFound、あれば ErrState。
func one(ctx context.Context, q querier, res sql.Result, err error, run string) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	if _, err := investigation(ctx, q, `i.run_id = ?`, run); err != nil {
		return err
	}
	return ErrState
}

// Investigation は実行の調査を返す。
func (s *Store) Investigation(ctx context.Context, run string) (Investigation, error) {
	return investigation(ctx, s.db, `i.run_id = ?`, run)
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

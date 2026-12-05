package store

import (
	"context"
	"encoding/json"
)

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

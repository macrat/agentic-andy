package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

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

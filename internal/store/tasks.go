package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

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

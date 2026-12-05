package store

import (
	"context"
	"strings"
	"time"
)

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

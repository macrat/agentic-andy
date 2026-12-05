package store

import (
	"context"
	"database/sql"
)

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

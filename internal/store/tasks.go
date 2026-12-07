package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Task はタスク。シナリオと起動条件はバージョン(Version)に持つ。
type Task struct {
	ID             string    `json:"id"`
	Title          string    `json:"title"`
	Description    string    `json:"description"`
	Enabled        bool      `json:"enabled"`
	BrowserVisible bool      `json:"browserVisible"`
	ActiveVersion  int       `json:"activeVersion"` // 0 なら承認済みのバージョンがない
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// Version はタスクのシナリオと起動条件の 1 つのバージョン。
type Version struct {
	TaskID    string          `json:"taskId"`
	Version   int             `json:"version"`
	Scenario  json.RawMessage `json:"scenario"`
	Triggers  json.RawMessage `json:"triggers"`
	Report    json.RawMessage `json:"report"`
	Signature string          `json:"-"`
	Author    string          `json:"author"` // human, ai, import
	Status    string          `json:"status"` // active, pending, rejected, old
	CreatedAt time.Time       `json:"createdAt"`
}

const (
	VersionActive   = "active"
	VersionPending  = "pending"
	VersionRejected = "rejected"
	VersionOld      = "old"
)

const taskCols = `id, title, description, enabled, browser_visible, COALESCE(active_version, 0), created_at, updated_at`

func scanTask(row interface{ Scan(...any) error }) (*Task, error) {
	var t Task
	var c, u int64
	err := row.Scan(&t.ID, &t.Title, &t.Description, &t.Enabled, &t.BrowserVisible, &t.ActiveVersion, &c, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt, t.UpdatedAt = Time(c), Time(u)
	return &t, nil
}

func (d *DB) Task(id string) (*Task, error) {
	return scanTask(d.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
}

// CreateTask はタスクと最初のバージョンを作る。
func (d *DB) CreateTask(t *Task, v *Version) error {
	return d.tx(func(tx *sql.Tx) error {
		n := now()
		if _, err := tx.Exec(`INSERT INTO tasks (id, title, description, enabled, browser_visible, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			t.ID, t.Title, t.Description, t.Enabled, t.BrowserVisible, n, n); err != nil {
			return err
		}
		v.TaskID, v.Version = t.ID, 1
		return insertVersion(tx, v)
	})
}

func insertVersion(tx *sql.Tx, v *Version) error {
	if _, err := tx.Exec(`INSERT INTO task_versions (task_id, version, scenario, triggers, report, signature, author, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.TaskID, v.Version, string(v.Scenario), string(v.Triggers), string(v.Report), v.Signature, v.Author, v.Status, now()); err != nil {
		return err
	}
	if v.Status == VersionActive {
		return activate(tx, v.TaskID, v.Version)
	}
	if v.Status == VersionPending {
		// 承認待ちは 1 つだけにする。前の承認待ちは新しいものに置き換わる。
		_, err := tx.Exec(`UPDATE task_versions SET status = ? WHERE task_id = ? AND status = ? AND version <> ?`, VersionRejected, v.TaskID, VersionPending, v.Version)
		return err
	}
	return nil
}

func activate(tx *sql.Tx, taskID string, version int) error {
	if _, err := tx.Exec(`UPDATE task_versions SET status = ? WHERE task_id = ? AND status = ?`, VersionOld, taskID, VersionActive); err != nil {
		return err
	}
	if err := notFoundIfNone(tx.Exec(`UPDATE task_versions SET status = ? WHERE task_id = ? AND version = ?`, VersionActive, taskID, version)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE task_versions SET status = ? WHERE task_id = ? AND status = ? AND version < ?`, VersionRejected, taskID, VersionPending, version); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE tasks SET active_version = ?, updated_at = ? WHERE id = ?`, version, now(), taskID)
	return err
}

// AddVersion はタスクに新しいバージョンを足す。
func (d *DB) AddVersion(v *Version) error {
	return d.tx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) + 1 FROM task_versions WHERE task_id = ?`, v.TaskID).Scan(&v.Version); err != nil {
			return err
		}
		return insertVersion(tx, v)
	})
}

// Activate は承認待ちのバージョンを有効にする。もう承認待ちでなければ(新しいバージョンに置き換わったなど) ErrNotFound。
func (d *DB) Activate(taskID string, version int) error {
	return d.tx(func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM task_versions WHERE task_id = ? AND version = ? AND status = ?`, taskID, version, VersionPending).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return activate(tx, taskID, version)
	})
}

// Reject は承認待ちのバージョンを取り下げる。承認待ちのそのバージョンがなければ ErrNotFound。
func (d *DB) Reject(taskID string, version int) error {
	return notFoundIfNone(d.db.Exec(`UPDATE task_versions SET status = ? WHERE task_id = ? AND version = ? AND status = ?`, VersionRejected, taskID, version, VersionPending))
}

func (d *DB) Version(taskID string, version int) (*Version, error) {
	var v Version
	var scen, trig, rep string
	var c int64
	err := d.db.QueryRow(`SELECT task_id, version, scenario, triggers, report, signature, author, status, created_at FROM task_versions WHERE task_id = ? AND version = ?`,
		taskID, version).Scan(&v.TaskID, &v.Version, &scen, &trig, &rep, &v.Signature, &v.Author, &v.Status, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.Scenario, v.Triggers, v.Report, v.CreatedAt = json.RawMessage(scen), json.RawMessage(trig), json.RawMessage(rep), Time(c)
	return &v, nil
}

// PendingVersion は承認待ちのバージョン。なければ nil。
func (d *DB) PendingVersion(taskID string) (*Version, error) {
	var n int
	err := d.db.QueryRow(`SELECT version FROM task_versions WHERE task_id = ? AND status = ? ORDER BY version DESC LIMIT 1`, taskID, VersionPending).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d.Version(taskID, n)
}

// UpdateTaskInfo はタイトル・説明文・ブラウザの表示を変える。
func (d *DB) UpdateTaskInfo(t *Task) error {
	_, err := d.db.Exec(`UPDATE tasks SET title = ?, description = ?, browser_visible = ?, updated_at = ? WHERE id = ?`,
		t.Title, t.Description, t.BrowserVisible, now(), t.ID)
	return err
}

func (d *DB) SetEnabled(id string, enabled bool) error {
	res, err := d.db.Exec(`UPDATE tasks SET enabled = ?, updated_at = ? WHERE id = ?`, enabled, now(), id)
	return notFoundIfNone(res, err)
}

// DeleteTask はタスクを消し、そのタスクの承認待ちを取り下げる。
func (d *DB) DeleteTask(id string) error {
	return d.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE approvals SET status = ?, decided_at = ? WHERE task_id = ? AND status = ?`, ApprovalSuperseded, now(), id, ApprovalPending); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM folder_seen WHERE task_id = ?`, id); err != nil {
			return err
		}
		return notFoundIfNone(tx.Exec(`DELETE FROM tasks WHERE id = ?`, id))
	})
}

func notFoundIfNone(res sql.Result, err error) error {
	n, err := affected(res, err)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// affected は Exec の結果から、変えた行の数を返す。
func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// FolderSeen は監視フォルダで処理済みのファイルかを返し、まだなら記録する。
func (d *DB) FolderSeen(taskID, path string, size, mtime int64) (bool, error) {
	res, err := d.db.Exec(`INSERT INTO folder_seen (task_id, path, size, mtime) VALUES (?, ?, ?, ?)
		ON CONFLICT(task_id, path) DO UPDATE SET size = excluded.size, mtime = excluded.mtime
		WHERE folder_seen.size <> excluded.size OR folder_seen.mtime <> excluded.mtime`, taskID, path, size, mtime)
	n, err := affected(res, err)
	return err == nil && n == 0, err
}

// ForgetFolderFile は、監視フォルダのファイルを処理済みでなくする(タスクに渡せなかったとき)。
func (d *DB) ForgetFolderFile(taskID, path string) error {
	_, err := d.db.Exec(`DELETE FROM folder_seen WHERE task_id = ? AND path = ?`, taskID, path)
	return err
}

// ActiveTriggers は、有効で承認済みのバージョンがあるタスクの起動のきっかけ(タスクの ID ごと)。
func (d *DB) ActiveTriggers() (map[string]json.RawMessage, error) {
	rows, err := d.db.Query(`SELECT t.id, v.triggers FROM tasks t JOIN task_versions v ON v.task_id = t.id AND v.version = t.active_version WHERE t.enabled`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var id, trig string
		if err := rows.Scan(&id, &trig); err != nil {
			return nil, err
		}
		out[id] = json.RawMessage(trig)
	}
	return out, rows.Err()
}

// TaskSummary はタスクの一覧の 1 行。シナリオと静的チェックの結果は読まない。
type TaskSummary struct {
	*Task
	Triggers   json.RawMessage // 有効なバージョンの起動のきっかけ
	Pending    bool            // 承認待ちのバージョンがある
	LastStatus string          // 最後の実行の状態
}

// TaskSummaries はタスクの一覧を作った順に返す。
func (d *DB) TaskSummaries() ([]*TaskSummary, error) {
	rows, err := d.db.Query(`SELECT t.id, t.title, t.description, t.enabled, t.browser_visible, COALESCE(t.active_version, 0), t.created_at, t.updated_at,
		COALESCE(v.triggers, '[]'),
		EXISTS(SELECT 1 FROM task_versions p WHERE p.task_id = t.id AND p.status = ?),
		COALESCE((SELECT r.status FROM runs r WHERE r.task_id = t.id ORDER BY r.started_at DESC LIMIT 1), '')
		FROM tasks t LEFT JOIN task_versions v ON v.task_id = t.id AND v.version = t.active_version
		ORDER BY t.created_at`, VersionPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TaskSummary{}
	for rows.Next() {
		var s TaskSummary
		var t Task
		var c, u int64
		var trig string
		if err := rows.Scan(&t.ID, &t.Title, &t.Description, &t.Enabled, &t.BrowserVisible, &t.ActiveVersion, &c, &u, &trig, &s.Pending, &s.LastStatus); err != nil {
			return nil, err
		}
		t.CreatedAt, t.UpdatedAt = Time(c), Time(u)
		s.Task, s.Triggers = &t, json.RawMessage(trig)
		out = append(out, &s)
	}
	return out, rows.Err()
}

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Approval は承認を待つもの。
type Approval struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"` // task, delete, disable, oneshot
	TaskID    string          `json:"taskId,omitempty"`
	Version   int             `json:"version,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	Status    string          `json:"status"` // Approval* のどれか
	CreatedAt time.Time       `json:"createdAt"`
}

const (
	ApprovalTask    = "task"
	ApprovalDelete  = "delete"
	ApprovalDisable = "disable"
	ApprovalOneShot = "oneshot"

	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	// ApprovalSuperseded は、新しいものに置き換わったか、対象が消えて意味を失った承認。
	ApprovalSuperseded = "superseded"
)

func (d *DB) CreateApproval(a *Approval) error {
	a.Status, a.CreatedAt = ApprovalPending, Time(now())
	_, err := d.db.Exec(`INSERT INTO approvals (id, kind, task_id, version, payload, status, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Kind, nullStr(a.TaskID), a.Version, string(a.Payload), a.Status, a.CreatedAt.UnixMilli())
	return err
}

func (d *DB) Approval(id string) (*Approval, error) {
	var a Approval
	var task sql.NullString
	var payload string
	var c int64
	err := d.db.QueryRow(`SELECT id, kind, task_id, COALESCE(version, 0), payload, status, created_at FROM approvals WHERE id = ?`, id).
		Scan(&a.ID, &a.Kind, &task, &a.Version, &payload, &a.Status, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.TaskID, a.Payload, a.CreatedAt = task.String, json.RawMessage(payload), Time(c)
	return &a, nil
}

// DecideApproval は承認待ちのものを決める。すでに決まっていたら false。
func (d *DB) DecideApproval(id, status string) (bool, error) {
	n, err := affected(d.db.Exec(`UPDATE approvals SET status = ?, decided_at = ? WHERE id = ? AND status = ?`, status, now(), id, ApprovalPending))
	return n > 0, err
}

// SetApprovalPayload は承認の中身を書き換える(単発実行を直したシナリオで承認したとき、実行したものを残す)。
func (d *DB) SetApprovalPayload(id string, payload []byte) error {
	_, err := d.db.Exec(`UPDATE approvals SET payload = ? WHERE id = ?`, string(payload), id)
	return err
}

// ReopenApproval は決めた承認を承認待ちに戻す(決めたあとの処理ができなかったとき)。
// その間にタスクの同じ種類の承認待ちができていれば、戻さずに取り下げる。
func (d *DB) ReopenApproval(id string) error {
	n, err := affected(d.db.Exec(`UPDATE approvals SET status = ?, decided_at = NULL WHERE id = ? AND status IN (?, ?)
		AND NOT EXISTS (SELECT 1 FROM approvals o WHERE o.id != approvals.id AND o.task_id = approvals.task_id AND o.kind = approvals.kind AND o.status = ?)`,
		ApprovalPending, id, ApprovalApproved, ApprovalRejected, ApprovalPending))
	if err != nil || n > 0 {
		return err
	}
	return d.WithdrawApproval(id)
}

// WithdrawApproval は決めた承認を取り下げる(決めたことが、もうできなくなったとき)。決めた承認がなければ ErrNotFound。
func (d *DB) WithdrawApproval(id string) error {
	return notFoundIfNone(d.db.Exec(`UPDATE approvals SET status = ?, decided_at = ? WHERE id = ? AND status IN (?, ?)`,
		ApprovalSuperseded, now(), id, ApprovalApproved, ApprovalRejected))
}

// SupersedeApprovals は、タスクの同じ種類の承認待ちを取り下げる(新しいものに置き換わるとき)。
// 取り下げた数を返す。
func (d *DB) SupersedeApprovals(taskID, kind string) (int64, error) {
	return affected(d.db.Exec(`UPDATE approvals SET status = ?, decided_at = ? WHERE task_id = ? AND kind = ? AND status = ?`,
		ApprovalSuperseded, now(), taskID, kind, ApprovalPending))
}

// ChatMessage はチャットの 1 つの発言かカード。
type ChatMessage struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	Role        string    `json:"role"` // user, coordinator
	Text        string    `json:"text"`
	CardKind    string    `json:"cardKind,omitempty"` // Card* のどれか
	CardRef     string    `json:"cardRef,omitempty"`
	Attachments []string  `json:"attachments,omitempty"`
	// Problem は、添付ファイルの一覧を読めなかったときのエラー(ほかの発言は読めるようにする)。
	Problem string `json:"problem,omitempty"`
}

// カードの種類。CardRef は、承認なら承認の ID、秘密情報なら入力の依頼の ID、失敗なら実行の ID。
const (
	CardApproval = "approval"
	CardSecret   = "secret"
	CardFailure  = "failure"
)

// HasCard は、その種類と参照先のカードを since 以降にチャットに出したかを返す。
func (d *DB) HasCard(kind, ref string, since time.Time) (bool, error) {
	var n int
	err := d.db.QueryRow(`SELECT COUNT(*) FROM chat WHERE card_kind = ? AND card_ref = ? AND at >= ?`, kind, ref, since.UnixMilli()).Scan(&n)
	return n > 0, err
}

func (d *DB) AddChat(m *ChatMessage) error {
	m.At = Time(now())
	var att any
	if len(m.Attachments) > 0 {
		s, err := toJSON(m.Attachments)
		if err != nil {
			return err
		}
		att = s
	}
	res, err := d.db.Exec(`INSERT INTO chat (at, role, text, card_kind, card_ref, attachments) VALUES (?, ?, ?, ?, ?, ?)`,
		m.At.UnixMilli(), m.Role, m.Text, m.CardKind, m.CardRef, att)
	if err != nil {
		return err
	}
	m.ID, err = res.LastInsertId()
	return err
}

// Chat はチャットの発言を古い順に返す。before が 0 でなければ、それより前の limit 件。
func (d *DB) Chat(before int64, limit int) ([]*ChatMessage, error) {
	q := `SELECT id, at, role, text, card_kind, card_ref, attachments FROM chat`
	args := []any{}
	if before > 0 {
		q += ` WHERE id < ?`
		args = append(args, before)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ChatMessage{}
	for rows.Next() {
		var m ChatMessage
		var at int64
		var att sql.NullString
		if err := rows.Scan(&m.ID, &at, &m.Role, &m.Text, &m.CardKind, &m.CardRef, &att); err != nil {
			return nil, err
		}
		m.At = Time(at)
		if m.Attachments, err = fromJSON[[]string](att); err != nil {
			m.Problem = "添付ファイルの一覧を読めません: " + err.Error()
		}
		out = append(out, &m)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

// History はコーディネーターの会話の記録(LLM に渡すもの)。
func (d *DB) History() ([]json.RawMessage, error) {
	rows, err := d.db.Query(`SELECT message FROM coordinator_history ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []json.RawMessage{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, json.RawMessage(s))
	}
	return out, rows.Err()
}

// SetHistory はコーディネーターの会話の記録を置き換える。
func (d *DB) SetHistory(msgs []json.RawMessage) error {
	return d.tx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM coordinator_history`); err != nil {
			return err
		}
		for _, m := range msgs {
			if _, err := tx.Exec(`INSERT INTO coordinator_history (message) VALUES (?)`, string(m)); err != nil {
				return err
			}
		}
		return nil
	})
}

// SecretRequest は、コーディネーターが利用者に頼んだ秘密情報の入力。
type SecretRequest struct {
	ID     string `json:"id"`
	Origin string `json:"origin"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
	Done   bool   `json:"done"`
}

func (d *DB) CreateSecretRequest(r *SecretRequest) error {
	_, err := d.db.Exec(`INSERT INTO secret_requests (id, origin, name, reason, created_at) VALUES (?, ?, ?, ?, ?)`, r.ID, r.Origin, r.Name, r.Reason, now())
	return err
}

func (d *DB) SecretRequest(id string) (*SecretRequest, error) {
	var r SecretRequest
	err := d.db.QueryRow(`SELECT id, origin, name, reason, done_at IS NOT NULL FROM secret_requests WHERE id = ?`, id).Scan(&r.ID, &r.Origin, &r.Name, &r.Reason, &r.Done)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SetSecretRequestDone は入力の依頼を済んだことにするか、済んでいないことに戻す。
// 済んだことにするとき、もう済んでいれば false。
func (d *DB) SetSecretRequestDone(id string, done bool) (bool, error) {
	if !done {
		return true, notFoundIfNone(d.db.Exec(`UPDATE secret_requests SET done_at = NULL WHERE id = ?`, id))
	}
	n, err := affected(d.db.Exec(`UPDATE secret_requests SET done_at = ? WHERE id = ? AND done_at IS NULL`, now(), id))
	return n > 0, err
}

// PendingApproval はタスクの種類 kind の承認待ちの ID。なければ空。
func (d *DB) PendingApproval(taskID, kind string) (string, error) {
	var id string
	err := d.db.QueryRow(`SELECT id FROM approvals WHERE task_id = ? AND kind = ? AND status = ? ORDER BY created_at DESC LIMIT 1`, taskID, kind, ApprovalPending).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

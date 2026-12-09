package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// 承認カードのボタン。
const (
	DecisionApprove = "approve" // 承認
	DecisionCancel  = "cancel"  // キャンセル
	DecisionOnce    = "once"    // 一度だけ承認
	DecisionAlways  = "always"  // 常に承認
	DecisionReject  = "reject"  // 拒否
)

// requestApproval は承認待ちを作り、チャットに承認カードを出す。
func (a *App) requestApproval(kind, taskID string, version int, payload any) (string, error) {
	if taskID != "" && kind != store.ApprovalTask {
		if id, err := a.db.PendingApproval(taskID, kind); err != nil || id != "" {
			return id, err
		}
	}
	ap := &store.Approval{ID: store.NewID("a"), Kind: kind, TaskID: taskID, Version: version, Payload: mustJSON(payload)}
	if err := a.db.CreateApproval(ap); err != nil {
		return "", err
	}
	title := a.taskTitle(taskID)
	var text string
	switch kind {
	case store.ApprovalTask:
		text = fmt.Sprintf("タスク「%s」の承認をお願いします。", title)
	case store.ApprovalDelete:
		text = fmt.Sprintf("タスク「%s」を削除してよいか確認をお願いします。", title)
	case store.ApprovalDisable:
		text = fmt.Sprintf("タスク「%s」を無効にしてよいか確認をお願いします。", title)
	case store.ApprovalOneShot:
		text = "シナリオを 1 回だけ実行する承認をお願いします。"
	}
	if err := a.postCard(text, store.CardApproval, ap.ID); err != nil {
		return "", err
	}
	return ap.ID, nil
}

// supersede は、新しいバージョンで意味を失った承認待ちを取り下げる。
func (a *App) supersede(taskID, kind string) error {
	n, err := a.db.SupersedeApprovals(taskID, kind)
	if n > 0 {
		a.bus.Publish(TopicChat, nil)
	}
	return err
}

// oneShotPayload は単発実行の承認待ちの中身。
type oneShotPayload struct {
	Scenario  json.RawMessage `json:"scenario"`
	Report    json.RawMessage `json:"report"` // 静的チェックの結果(*scenario.Report)
	Purpose   string          `json:"purpose"`
	Endpoints []string        `json:"endpoints"` // 「常に承認」で覚える相手
}

// decisions は、承認カードで決めたことをしている途中の承認。
// できなければ承認待ちに戻るので、その間に読んだカードは決まったものとして扱わせない。
type decisions struct {
	mu    sync.Mutex
	count map[string]int    // 承認の ID ごとの、決めている途中の数
	gen   map[string]uint64 // 承認の ID ごとの、決め始めるか決め終えた回数。決まった承認のものは消す
}

func (d *decisions) change(id string, n int) {
	if d.count == nil {
		d.count, d.gen = map[string]int{}, map[string]uint64{}
	}
	if d.count[id] += n; d.count[id] <= 0 {
		delete(d.count, id)
	}
	d.gen[id]++
}

func (d *decisions) begin(id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.change(id, 1)
}

// end は決め終えたことを残す。decided なら(承認待ちに戻らないので)、ほかに決めている途中がなければ回数を忘れる
// (回数が消えても、読む前と後で回数が違うので、during は決めている途中だったかもしれないとする)。
func (d *decisions) end(id string, decided bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.change(id, -1)
	if decided && d.count[id] == 0 {
		delete(d.gen, id)
	}
}

func (d *decisions) state(id string) (bool, uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.count[id] > 0, d.gen[id]
}

// during は read の間に id を決めている途中だったかもしれないか。
func (d *decisions) during(id string, read func() error) (bool, error) {
	before, g1 := d.state(id)
	err := read()
	after, g2 := d.state(id)
	return before || after || g1 != g2, err
}

// ApprovalView は承認カードに出すもの。
type ApprovalView struct {
	*store.Approval
	Task *store.Task `json:"task,omitempty"`
	// Version は承認するバージョン、Previous はいま動いているバージョン(変更の承認で変わったところを示すため)。
	Version  *VersionView `json:"version,omitempty"`
	Previous *VersionView `json:"previous,omitempty"`
	// OneShot は単発実行の承認のときのシナリオ。
	OneShot json.RawMessage `json:"oneShot,omitempty"`
	// Problem は、カードに出すバージョンを読めなかったときのエラー。承認するバージョンを読めなければ承認できない。
	Problem string `json:"problem,omitempty"`
	// Deciding は、決めたことをしている途中かもしれないこと。できなければ承認待ちに戻る。
	Deciding bool `json:"deciding,omitempty"`
}

func (a *App) ApprovalView(id string) (*ApprovalView, error) {
	var ap *store.Approval
	deciding, err := a.deciding.during(id, func() (err error) {
		ap, err = a.db.Approval(id)
		return err
	})
	if err != nil {
		return nil, err
	}
	v := &ApprovalView{Approval: ap, Deciding: deciding}
	if ap.TaskID != "" {
		v.Task, err = a.db.Task(ap.TaskID)
		if errors.Is(err, store.ErrNotFound) {
			return v, nil // タスクは消えた(削除の承認のあとなど)。承認そのものは見せる
		}
		if err != nil {
			return nil, err
		}
		// 読めないバージョンがあっても、カードは出してキャンセルできるようにする。
		var errs []error
		if ap.Version > 0 {
			if v.Version, err = a.readableVersion(ap.TaskID, ap.Version); err != nil {
				errs = append(errs, fmt.Errorf("承認するバージョン %d を読めません: %w", ap.Version, err))
			}
		}
		if active := v.Task.ActiveVersion; active > 0 && active != ap.Version {
			if v.Previous, err = a.readableVersion(ap.TaskID, active); err != nil {
				errs = append(errs, fmt.Errorf("いま動いているバージョン %d を読めません: %w", active, err))
			}
		}
		if err := errors.Join(errs...); err != nil {
			v.Problem = err.Error()
		}
	}
	if ap.Kind == store.ApprovalOneShot {
		v.OneShot = ap.Payload
	}
	return v, nil
}

// readableVersion は、トリガーまで読めたバージョン。
func (a *App) readableVersion(taskID string, version int) (*VersionView, error) {
	v, err := a.versionView(taskID, version)
	if err == nil && v.Problem != "" {
		return nil, errors.New(v.Problem)
	}
	return v, err
}

// Decide は承認カードのボタンを押したときの処理。edited は、単発実行の承認で利用者がカードの上で直したシナリオ(直していなければ空)。
func (a *App) Decide(id, decision string, edited json.RawMessage) error {
	if string(bytes.TrimSpace(edited)) == "null" {
		edited = nil // 画面は、直していなければ null を送る
	}
	ap, err := a.db.Approval(id)
	if err != nil {
		return err
	}
	allowed := []string{DecisionApprove, DecisionCancel}
	if ap.Kind == store.ApprovalOneShot {
		allowed = []string{DecisionOnce, DecisionAlways, DecisionReject}
	}
	if !slices.Contains(allowed, decision) {
		return fmt.Errorf("この承認では %q は選べません", decision)
	}
	approved := decision != DecisionCancel && decision != DecisionReject
	if approved && ap.Kind == store.ApprovalTask {
		// 利用者が見られなかったバージョンは承認させない。
		if _, err := a.readableVersion(ap.TaskID, ap.Version); err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("承認するバージョンを読めないので承認できません: %w", err)
		}
	}
	var oneShot oneShotPayload
	if ap.Kind == store.ApprovalOneShot {
		if err := json.Unmarshal(ap.Payload, &oneShot); err != nil {
			if approved {
				return fmt.Errorf("承認するシナリオを読めないので承認できません: %w", err)
			}
			oneShot = oneShotPayload{Purpose: "読めません"} // 拒否はできるようにする
		}
		if len(edited) > 0 && approved {
			_, rep := a.Check(edited, nil)
			if !rep.OK() {
				return &ProblemsError{rep}
			}
			oneShot.Scenario, oneShot.Report, oneShot.Endpoints = edited, mustJSON(rep), endpoints(rep)
		}
	} else if len(edited) > 0 {
		return errors.New("タスクのシナリオは、タスクの保存で直してください")
	}
	status := store.ApprovalRejected
	if approved {
		status = store.ApprovalApproved
	}
	a.deciding.begin(id)
	defer a.bus.Publish(TopicChat, nil)
	decided := true                                // 承認待ちに戻したときだけ false
	defer func() { a.deciding.end(id, decided) }() // 知らせる前に、決め終えたものとして見せる
	ok, err := a.db.DecideApproval(id, status)
	if err != nil {
		decided = false
		return err
	}
	if !ok {
		return errors.New("この承認はすでに決まっているか、取り下げられています")
	}
	if err := a.carryOut(ap, decision, oneShot); err != nil {
		// 決めたことをできなかったので、カードを承認待ちに戻して、もう一度押せるようにする。
		// 対象のタスクが消えていれば、押し直してもできないので取り下げる。
		if errors.Is(err, store.ErrNotFound) {
			if rerr := a.db.WithdrawApproval(id); rerr != nil {
				err = errors.Join(err, fmt.Errorf("承認カードを取り下げられません: %w", rerr))
			}
		} else {
			decided = false
			if rerr := a.db.ReopenApproval(id); rerr != nil {
				err = errors.Join(err, fmt.Errorf("承認カードを承認待ちに戻せません: %w", rerr))
			}
		}
		return err
	}
	if len(edited) > 0 && approved {
		// カードには、承認して実行したもの(直したシナリオ)を残す。
		if err := a.db.SetApprovalPayload(id, mustJSON(oneShot)); err != nil {
			a.Alert("単発実行は直したシナリオで始めましたが、承認カードには直す前のシナリオが残っています", err)
		}
	}
	return nil
}

// carryOut は承認カードで決めたことをする。
func (a *App) carryOut(ap *store.Approval, decision string, oneShot oneShotPayload) error {
	title := a.taskTitle(ap.TaskID)
	if decision == DecisionCancel || decision == DecisionReject {
		switch ap.Kind {
		case store.ApprovalOneShot:
			a.coord.note(fmt.Sprintf("利用者が単発実行(目的: %s)を拒否しました。", oneShot.Purpose))
			return nil
		case store.ApprovalTask:
			if err := a.db.Reject(ap.TaskID, ap.Version); err != nil {
				return err
			}
			a.bus.Publish(TopicTasks, ap.TaskID)
			defer a.versionRejected(ap.TaskID) // キャンセルを伝えたあとで
		}
		a.coord.note(fmt.Sprintf("利用者が承認カード(%s、タスク「%s」)をキャンセルしました。", ap.Kind, title))
		return nil
	}
	switch ap.Kind {
	case store.ApprovalTask:
		if err := a.db.Activate(ap.TaskID, ap.Version); err != nil {
			return err
		}
		a.versionActivated(ap.TaskID)
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」のバージョン %d を承認しました。", title, ap.Version))
	case store.ApprovalDisable:
		if err := a.db.SetEnabled(ap.TaskID, false); err != nil {
			return err
		}
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」の無効化を承認しました。", title))
	case store.ApprovalDelete:
		if err := a.deleteTask(ap.TaskID); err != nil {
			return err
		}
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」の削除を承認しました。", title))
	case store.ApprovalOneShot:
		if _, err := a.startOneShot(oneShot.Scenario, oneShot.Purpose); err != nil {
			return fmt.Errorf("実行を始められませんでした: %w", err)
		}
		// 実行は始めたので、カードは承認のまま、覚えられなかったことを知らせる(押し直すと二重に実行するため)。
		if decision == DecisionAlways {
			if err := a.db.AddAlwaysApproved(oneShot.Endpoints...); err != nil {
				a.Alert("「常に承認」した送り先を覚えられませんでした。次の単発実行では承認を求めます", err)
			}
		}
	}
	a.bus.Publish(TopicTasks, ap.TaskID)
	return nil
}

// localSources は外とつながらない読み先(起動のきっかけ、データストア、アーティファクト)。
var localSources = []string{scenario.SrcTrigger, scenario.SrcStore, scenario.SrcArtifact}

// endpoints は、シナリオが外とつながる相手(送り先と、外の読み先)。単発実行の承認はこれで決める。
func endpoints(r *scenario.Report) []string {
	set := map[string]bool{}
	for _, s := range r.Sends {
		set[s.Dest] = true
	}
	for _, rd := range r.Reads {
		if !slices.Contains(localSources, rd.Source) {
			set[rd.Source] = true
		}
	}
	for _, s := range r.Secrets {
		set[s.Origin] = true
	}
	return slices.Sorted(maps.Keys(set))
}

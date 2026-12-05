package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
		if id, err := a.DB.PendingApproval(taskID, kind); err != nil || id != "" {
			return id, err
		}
	}
	ap := &store.Approval{ID: store.NewID("a"), Kind: kind, TaskID: taskID, Version: version, Payload: mustJSON(payload)}
	if err := a.DB.CreateApproval(ap); err != nil {
		return "", err
	}
	title := ""
	if t, err := a.DB.Task(taskID); err == nil {
		title = t.Title
	}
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
	if err := a.postCard(text, "approval", ap.ID); err != nil {
		return "", err
	}
	return ap.ID, nil
}

// supersede は、新しいバージョンで意味を失った承認待ちを取り下げる。
func (a *App) supersede(taskID, kind string) error {
	ids, err := a.DB.SupersedeApprovals(taskID, kind)
	for range ids {
		a.Bus.Publish(TopicChat, nil)
	}
	return err
}

// oneShotPayload は単発実行の承認待ちの中身。
type oneShotPayload struct {
	Scenario  json.RawMessage  `json:"scenario"`
	Report    *scenario.Report `json:"report"`
	Purpose   string           `json:"purpose"`
	Endpoints []string         `json:"endpoints"` // 「常に承認」で覚える相手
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
}

func (a *App) ApprovalView(id string) (*ApprovalView, error) {
	ap, err := a.DB.Approval(id)
	if err != nil {
		return nil, err
	}
	v := &ApprovalView{Approval: ap}
	if ap.TaskID != "" {
		if t, err := a.DB.Task(ap.TaskID); err == nil {
			v.Task = t
			if ap.Version > 0 {
				if ver, err := a.DB.Version(ap.TaskID, ap.Version); err == nil {
					v.Version = versionView(ver)
				}
			}
			if t.ActiveVersion > 0 && t.ActiveVersion != ap.Version {
				if ver, err := a.DB.Version(ap.TaskID, t.ActiveVersion); err == nil {
					v.Previous = versionView(ver)
				}
			}
		}
	}
	if ap.Kind == store.ApprovalOneShot {
		v.OneShot = ap.Payload
	}
	return v, nil
}

// Decide は承認カードのボタンを押したときの処理。
func (a *App) Decide(id, decision string) error {
	ap, err := a.DB.Approval(id)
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
	status := store.ApprovalRejected
	if approved {
		status = store.ApprovalApproved
	}
	ok, err := a.DB.DecideApproval(id, status)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("この承認はすでに決まっているか、取り下げられています")
	}
	defer a.Bus.Publish(TopicChat, nil)
	title := ap.TaskID
	if t, err := a.DB.Task(ap.TaskID); err == nil {
		title = t.Title
	}
	if !approved {
		if ap.Kind == store.ApprovalTask {
			if err := a.DB.Reject(ap.TaskID, ap.Version); err != nil {
				return err
			}
			a.Bus.Publish(TopicTasks, ap.TaskID)
		}
		a.coord.note(fmt.Sprintf("利用者が承認カード(%s、タスク「%s」)をキャンセルしました。", ap.Kind, title))
		return nil
	}
	switch ap.Kind {
	case store.ApprovalTask:
		if err := a.DB.Activate(ap.TaskID, ap.Version); err != nil {
			return err
		}
		a.versionActivated(ap.TaskID)
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」のバージョン %d を承認しました。", title, ap.Version))
	case store.ApprovalDisable:
		if err := a.DB.SetEnabled(ap.TaskID, false); err != nil {
			return err
		}
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」の無効化を承認しました。", title))
	case store.ApprovalDelete:
		a.cancelTaskRuns(ap.TaskID)
		if err := a.DB.DeleteTask(ap.TaskID); err != nil {
			return err
		}
		a.coord.note(fmt.Sprintf("利用者がタスク「%s」の削除を承認しました。", title))
	case store.ApprovalOneShot:
		var p struct {
			Scenario  json.RawMessage
			Purpose   string
			Endpoints []string
		}
		if err := json.Unmarshal(ap.Payload, &p); err != nil {
			return err
		}
		if decision == DecisionAlways {
			if err := a.DB.AddAlwaysApproved(p.Endpoints...); err != nil {
				return err
			}
		}
		if _, err := a.startOneShot(p.Scenario, p.Purpose); err != nil {
			a.coord.note("承認された単発実行を始められませんでした: " + err.Error())
		}
	}
	a.Bus.Publish(TopicTasks, ap.TaskID)
	return nil
}

// localSources は外とつながらない読み先(作業フォルダのファイル、時刻、起動のきっかけ、データストア、アーティファクト)。
var localSources = []string{scenario.SrcFile, scenario.SrcTime, scenario.SrcTrigger, scenario.SrcStore, scenario.SrcArtifact}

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
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

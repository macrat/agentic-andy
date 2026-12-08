package app

import (
	"errors"
	"fmt"

	"github.com/macrat/agentic-andy/internal/store"
)

// 失敗カードのボタン。
const (
	FailureFix     = "fix"     // 修正
	FailureSkip    = "skip"    // スキップ
	FailureDisable = "disable" // タスクを無効化
)

// DecideFailure は失敗カードのボタンを押したときの処理。
func (a *App) DecideFailure(runID, decision string) error {
	run, err := a.decideFailure(runID, decision)
	if err != nil || decision != FailureFix {
		return err
	}
	a.bus.Publish(TopicChat, nil)
	a.bus.Publish(TopicRuns, runID)
	// 記録したあとに読む(記録する前に直ったバージョンが有効になっても、ここか versionActivated のどちらかで続ける)。
	a.continueFix(run)
	return nil
}

// decideFailure は、まだ対応の決まっていない失敗に decision を記録する。スキップと無効化は実行を終わらせる。
func (a *App) decideFailure(runID, decision string) (*store.Run, error) {
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	run, err := a.db.Run(runID)
	if err != nil {
		return nil, err
	}
	if run.Status != store.RunFailed || run.Decision != "" || run.EndedAt != nil {
		return nil, errors.New("この失敗はすでに対応が決まっています")
	}
	switch decision {
	case FailureFix:
		if run.TaskID == "" {
			return nil, errors.New("タスクでない実行は直せません")
		}
		run.Decision = FailureFix
		return run, a.db.UpdateRun(run)
	case FailureSkip:
		return run, a.endStoppedLocked(run, store.RunCanceled, FailureSkip)
	case FailureDisable:
		if err := a.db.SetEnabled(run.TaskID, false); err != nil {
			return nil, err
		}
		a.bus.Publish(TopicTasks, run.TaskID)
		return run, a.endStoppedLocked(run, store.RunCanceled, FailureDisable)
	}
	return nil, fmt.Errorf("失敗への対応 %q はありません", decision)
}

// versionActivated は、タスクの有効なバージョンが変わったときに、修正を待っていた実行を新しいバージョンで再開する。
func (a *App) versionActivated(taskID string) {
	runs, err := a.db.OpenRuns(taskID)
	if err != nil {
		a.Alert(fmt.Sprintf("タスク「%s」を直しましたが、修正を待つ実行を探せません", a.taskTitle(taskID)), err)
		return
	}
	for _, r := range runs {
		if awaitingFix(r) {
			if err := a.resumeIf(r.ID, awaitingFix); err != nil && !errors.Is(err, errStateChanged) {
				a.failToContinue(r.ID, "直したバージョンで続けられません: "+err.Error())
			}
		}
	}
	a.bus.Publish(TopicTasks, taskID)
}

// versionRejected は、タスクの直したバージョンが承認されなかったときに呼ぶ。そのバージョンを待っていた「修正」の実行は、
// コーディネーターに直す依頼を伝え直す。
func (a *App) versionRejected(taskID string) {
	runs, err := a.db.OpenRuns(taskID)
	if err != nil {
		a.Alert(fmt.Sprintf("タスク「%s」の変更はキャンセルされましたが、修正を待つ実行を探せません", a.taskTitle(taskID)), err)
		return
	}
	for _, r := range runs {
		if awaitingFix(r) {
			a.continueFix(r)
		}
	}
}

// continueFix は、「修正」を選んだ実行を続ける(選んだときと、選んだまま終了した次の起動で呼ぶ)。
// タスクがもう直っていれば(調査セッションや人が直したとき)そのバージョンで再開し、直したバージョンが承認を待っていれば待ち
// (承認されたら versionActivated で続く)、どちらでもなければ直す依頼をコーディネーターに伝える(依頼は終了で消えるため、起動のたびに)。
func (a *App) continueFix(r *store.Run) {
	t, err := a.db.Task(r.TaskID)
	if err != nil {
		a.log.Warn("直ったバージョンがあるかを確かめられません", "run", r.ID, "err", err)
		a.coord.wake(fixRequest(r)) // 「修正」は記録したので、コーディネーターに直してもらう(押し直させない)
		return
	}
	if t.ActiveVersion != r.Version {
		if err := a.resumeIf(r.ID, awaitingFix); err != nil {
			if errors.Is(err, errStateChanged) || !a.stillStopped(r.ID) { // ほかで再開した(か、アプリを閉じている)
				return
			}
			a.coord.wake(fixRequest(r) + fmt.Sprintf("\nいま有効なバージョン %d では続けられません: %s", t.ActiveVersion, err))
			return
		}
		a.coord.note(fmt.Sprintf("タスク「%s」の実行 %s は、失敗のあとにタスクが直っていたので、バージョン %d で続けました。", t.Title, r.ID, t.ActiveVersion))
		return
	}
	if pending, err := a.db.PendingVersion(r.TaskID); err == nil && pending != nil {
		return
	}
	a.coord.wake(fixRequest(r))
}

// awaitingFix は、失敗カードで「修正」を選び、直したバージョンを待っている実行か。
func awaitingFix(r *store.Run) bool { return r.Status == store.RunFailed && r.Decision == FailureFix }

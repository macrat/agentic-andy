package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// 失敗カードのボタン。
const (
	FailureFix     = "fix"     // 修正
	FailureSkip    = "skip"    // スキップ
	FailureDisable = "disable" // タスクを無効化
)

// activeRun は、このプロセスが持っている実行。失敗や待機の間も、ブラウザなどを開いたまま持つ。
type activeRun struct {
	mu       sync.Mutex
	env      *engine.Env
	cancel   context.CancelFunc // 実行中のときだけ
	timer    *time.Timer        // 待機中のときだけ
	canceled bool               // 利用者などが中止した(エンジンが止まったあとに届いた中止も、結果を中止にする)
}

func (r *activeRun) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cancel != nil {
		r.cancel()
	}
	if r.timer != nil {
		r.timer.Stop()
	}
}

func (r *activeRun) running() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancel != nil
}

// RunTrigger は実行を起動したきっかけ。シナリオの $trigger になる。
type RunTrigger struct {
	Type    string `json:"type"`
	Time    string `json:"time,omitempty"`    // schedule の予定時刻
	File    string `json:"file,omitempty"`    // folder のファイル(作業フォルダの中のパス)
	Name    string `json:"name,omitempty"`    // folder のファイル名
	Purpose string `json:"purpose,omitempty"` // oneshot と probe の目的
}

// きっかけの種類のうち、トリガーでないもの。
const (
	TriggerManual  = "manual"  // 利用者かコーディネーターが実行した
	TriggerOneShot = "oneshot" // コーディネーターが頼んだ単発実行
	TriggerProbe   = "probe"   // 調査セッションが確かめるための単発実行。待つ人がいるあいだだけ動く
)

// triggerVars は、andy.db に保存した実行のきっかけ(RunTrigger の JSON)を、シナリオの変数にする。
func triggerVars(raw json.RawMessage) (map[string]any, error) {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("実行のきっかけを読めません: %w", err)
	}
	return map[string]any{scenario.TriggerVar: v}, nil
}

// StartTask はタスクの有効なバージョンを実行する。file があれば作業フォルダの trigger/ に写して渡す。
func (a *App) StartTask(taskID string, trigger RunTrigger, file string) (*store.Run, error) {
	t, err := a.db.Task(taskID)
	if err != nil {
		return nil, err
	}
	if t.ActiveVersion == 0 {
		return nil, errors.New("承認済みのバージョンがないので実行できません")
	}
	v, err := a.db.Version(taskID, t.ActiveVersion)
	if err != nil {
		return nil, err
	}
	return a.startRun(&store.Run{TaskID: taskID, Version: v.Version, Scenario: v.Scenario, BrowserVisible: t.BrowserVisible}, trigger, file)
}

// startRun は run(ID・状態・作業フォルダは入れる)を記録して実行を始める。
func (a *App) startRun(run *store.Run, trigger RunTrigger, file string) (*store.Run, error) {
	s, err := scenario.Parse(run.Scenario)
	if err != nil {
		return nil, err
	}
	if a.ctx.Err() != nil && (run.TaskID == "" || file != "") { // 下で断るものは、ファイルを写す前に断る
		return nil, errClosing
	}
	work, err := os.MkdirTemp("", "andy-run-")
	if err != nil {
		return nil, err
	}
	if file != "" {
		name := filepath.Base(file)
		if err := copyFile(file, filepath.Join(work, "trigger", name)); err != nil {
			return nil, errors.Join(fmt.Errorf("監視フォルダのファイルを受け取れません: %w", err), os.RemoveAll(work))
		}
		trigger.File, trigger.Name = "trigger/"+name, name
	}
	run.ID, run.Trigger, run.Status, run.WorkDir = store.NewID("r"), mustJSON(trigger), store.RunRunning, work
	vars, err := triggerVars(run.Trigger)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(work))
	}
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	closing := a.ctx.Err() != nil
	// 閉じる途中に起動したタスクは、記録だけして次の起動で始める。タスクでない実行と、監視フォルダのファイルを
	// 受け取る実行(作業フォルダのファイルは次の起動まで残るとは限らない。ファイルは次の起動でまた渡す)は断る。
	if a.closed || closing && (run.TaskID == "" || file != "") {
		return nil, errors.Join(errClosing, os.RemoveAll(work))
	}
	if run.TaskID != "" && a.deleting[run.TaskID] > 0 {
		return nil, errors.Join(errDeleting, os.RemoveAll(work))
	}
	if err := a.db.CreateRun(run); err != nil {
		return nil, errors.Join(err, os.RemoveAll(work))
	}
	if closing {
		a.bus.Publish(TopicRuns, run.ID)
	} else {
		a.launch(run, s, engine.NewState(s, vars), nil)
	}
	return run, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	return out.Close()
}

// startOneShot はタスクにしないシナリオを 1 回実行する(コーディネーターが頼んだもの)。終わったらコーディネーターに伝える。
func (a *App) startOneShot(raw json.RawMessage, purpose string) (*store.Run, error) {
	return a.startRun(&store.Run{Scenario: raw}, RunTrigger{Type: TriggerOneShot, Purpose: purpose}, "")
}

// RunScenario は、利用者が渡したシナリオを 1 回実行し、終わるまで待つ(CLI の run)。
func (a *App) RunScenario(ctx context.Context, raw json.RawMessage) (*store.Run, error) {
	if _, rep := a.Check(raw, nil); !rep.OK() {
		return nil, &ProblemsError{rep}
	}
	return a.runAndWait(ctx, raw, RunTrigger{Type: TriggerManual})
}

// errProbeWaits は、調査の単発実行が待機したこと。待つ人の手を長く止めないので、中止する。
var errProbeWaits = errors.New("待機するシナリオは、調査では実行できません(中止しました)")

// runAndWait はシナリオを 1 回実行し、終わるまで待つ。ctx が終わったら中止する。
// 調査の単発実行(TriggerProbe)は、待機したら中止して errProbeWaits を返す。
func (a *App) runAndWait(ctx context.Context, raw json.RawMessage, trigger RunTrigger) (*store.Run, error) {
	changed := make(chan struct{}, 1)
	var id atomic.Value
	unsub := a.bus.Subscribe(func(topic string, data any) {
		if topic == TopicRuns && data == id.Load() {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()
	run, err := a.startRun(&store.Run{Scenario: raw}, trigger, "")
	if err != nil {
		return nil, err
	}
	id.Store(run.ID)
	cancel := func(r *store.Run, cause error) (*store.Run, error) {
		if err := a.Cancel(run.ID); err != nil && !errors.Is(err, errRunEnded) {
			return r, errors.Join(cause, fmt.Errorf("実行 %s を中止できません: %w", run.ID, err))
		}
		return r, cause
	}
	for {
		r, err := a.db.Run(run.ID)
		if err != nil {
			return nil, err
		}
		if r.EndedAt != nil && a.activeFor(run.ID, false) == nil {
			return r, nil
		}
		if trigger.Type == TriggerProbe && r.Status == store.RunWaiting {
			return cancel(r, errProbeWaits)
		}
		select {
		case <-ctx.Done():
			return cancel(r, ctx.Err())
		case <-changed:
		}
	}
}

// activeFor はこのプロセスが持っている実行を返す。create なら、なければ作る。
func (a *App) activeFor(runID string, create bool) *activeRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	ar := a.active[runID]
	if ar == nil && create {
		ar = &activeRun{}
		a.active[runID] = ar
	}
	return ar
}

// launch は実行を始める(再開も)。env が nil なら新しく作る。
func (a *App) launch(run *store.Run, s *scenario.Scenario, state *engine.State, env *engine.Env) {
	if env == nil {
		env = &engine.Env{RunID: run.ID, TaskID: run.TaskID, WorkDir: run.WorkDir, BrowserVisible: run.BrowserVisible, Services: newServices(a)}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	ar := a.activeFor(run.ID, true)
	ar.mu.Lock()
	ar.env, ar.cancel = env, cancel
	if ar.timer != nil {
		ar.timer.Stop()
		ar.timer = nil
	}
	ar.mu.Unlock()
	a.bus.Publish(TopicRuns, run.ID)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		m := &engine.Machine{Scenario: s, Ops: a.ops, State: state, Journal: &journal{a: a, run: run}, Env: env}
		out := m.Run(ctx)
		cancel()
		a.finish(ar, run, out)
	}()
}

func (a *App) finish(ar *activeRun, run *store.Run, out engine.Outcome) {
	a.lifecycle.Lock()
	a.settle(ar, run, out)
}

// settle は実行の結果を保存し、lifecycle を放してから後のこと(片付け・待機・調査)をする。lifecycle を持って呼ぶ。
func (a *App) settle(ar *activeRun, run *store.Run, out engine.Outcome) {
	ar.mu.Lock()
	ar.cancel = nil
	canceled := ar.canceled
	ar.canceled = false
	ar.mu.Unlock()
	if canceled && out.Status != engine.Succeeded && out.Status != engine.Canceled {
		// エンジンが止まったあとに届いた中止も、中止として残す。
		out = engine.Outcome{Status: engine.Canceled, Step: stoppedAt(run, out.Step), Error: "中止しました"}
	}
	defer a.bus.Publish(TopicRuns, run.ID)
	if out.Status == engine.Canceled && !canceled && a.ctx.Err() != nil {
		a.lifecycle.Unlock()
		// アプリを閉じただけなので、次に起動したときに止まった位置から続ける。
		a.release(run.ID, false)
		return
	}
	run.Status, run.ErrorStep, run.Error, run.WaitUntil, run.Output, run.Decision = string(out.Status), out.Step, out.Error, nil, nil, ""
	if out.Status == engine.Succeeded {
		run.Output = mustJSON(out.Output)
	}
	if out.Status == engine.Waiting {
		w := out.WaitUntil
		run.WaitUntil = &w
	}
	err := a.db.UpdateRun(run)
	if out.Status == engine.Waiting {
		a.wakeAt(run.ID, out.WaitUntil) // 待機を中止されてからタイマーを掛けないように、保存と一緒に
	}
	a.lifecycle.Unlock()
	if err != nil {
		a.Alert(fmt.Sprintf("タスク「%s」の実行 %s の結果を保存できません", a.taskTitle(run.TaskID), run.ID), err)
	}
	switch {
	case run.Ended():
		a.release(run.ID, true)
	case out.Status == engine.Waiting:
	default: // タスクの失敗
		a.goBackground(func(ctx context.Context) { a.investigate(ctx, run.ID) })
	}
	var trig RunTrigger
	if err := json.Unmarshal(run.Trigger, &trig); err != nil {
		a.Alert(fmt.Sprintf("実行 %s のきっかけを読めません", run.ID), err)
	} else if trig.Type == TriggerOneShot {
		a.reportOneShot(run, out)
	}
}

// release は実行を手放す。done なら作業フォルダも消す。片付けてから手放す(手放した実行は片付いている)。
func (a *App) release(runID string, done bool) {
	ar := a.activeFor(runID, false)
	defer func() {
		a.mu.Lock()
		delete(a.active, runID)
		a.mu.Unlock()
	}()
	var errs []error
	if ar != nil && ar.env != nil {
		errs = append(errs, ar.env.Close())
	}
	if done {
		r, err := a.db.Run(runID)
		if err == nil && r.WorkDir != "" {
			err = os.RemoveAll(r.WorkDir)
		}
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		a.Alert(fmt.Sprintf("実行 %s の後片付けができません(一時ファイルが残っている可能性があります)", runID), err)
	}
}

// wakeAt は待機している実行を、時刻になったら再開する。
func (a *App) wakeAt(runID string, at time.Time) {
	ar := a.activeFor(runID, true)
	ar.mu.Lock()
	defer ar.mu.Unlock()
	if ar.timer != nil {
		ar.timer.Stop()
	}
	ar.timer = time.AfterFunc(time.Until(at), func() {
		if err := a.resumeIf(runID, isWaiting); err != nil && !errors.Is(err, errStateChanged) {
			a.failToContinue(runID, "待機していた実行を再開できません: "+err.Error())
		}
	})
}

// stillStopped は、実行が止まったまま(終わっても動いてもいない)か。アプリを閉じているときは偽。
func (a *App) stillStopped(runID string) bool {
	if a.ctx.Err() != nil {
		return false
	}
	if ar := a.activeFor(runID, false); ar != nil && ar.running() {
		return false
	}
	r, err := a.db.Run(runID)
	if err != nil {
		a.Alert(fmt.Sprintf("実行 %s を続けられるかを確かめられません", runID), err)
		return false
	}
	return r.EndedAt == nil
}

// failToContinue は、続けられなくなった実行を失敗として終え、失敗と同じく調べて知らせる。
func (a *App) failToContinue(runID, msg string) {
	a.lifecycle.Lock()
	if !a.stillStopped(runID) {
		a.lifecycle.Unlock()
		return
	}
	run, err := a.db.Run(runID)
	if err != nil {
		a.lifecycle.Unlock()
		a.Alert(fmt.Sprintf("実行 %s を失敗として終えられません(%s)", runID, msg), err)
		return
	}
	a.settle(a.activeFor(runID, true), run, engine.Outcome{Status: engine.Failed, Step: stoppedAt(run, run.ErrorStep), Error: msg})
}

// stoppedAt は実行が止まったステップ。step が空なら(待機していたときなど)、保存した状態の位置。
func stoppedAt(run *store.Run, step string) string {
	if step == "" && len(run.State) > 0 {
		var st engine.State
		if err := json.Unmarshal(run.State, &st); err == nil {
			step = st.Position()
		}
	}
	return step
}

// Resume は止まった実行を、止まった位置から続ける。タスクの実行は、いま有効なバージョンのシナリオで続ける。
func (a *App) Resume(runID string) error { return a.resumeIf(runID, nil) }

// errStateChanged は、再開すると決めたあとで、実行の状態がほかで変わったこと(再開しない)。
var errStateChanged = errors.New("実行の状態が変わったので、再開しません")

// resumeIf は、実行がまだ expect を満たしていれば再開する(決めたときに読んだ状態から変わっていれば errStateChanged)。
func (a *App) resumeIf(runID string, expect func(*store.Run) bool) error {
	a.lifecycle.Lock() // 同じ実行を二つ同時に始めない(launch で動いている印が付くまで)
	defer a.lifecycle.Unlock()
	if a.ctx.Err() != nil {
		return errClosing
	}
	ar := a.activeFor(runID, false)
	if ar != nil && ar.running() {
		return errors.New("この実行は動いています")
	}
	run, err := a.db.Run(runID)
	if err != nil {
		return err
	}
	if run.EndedAt != nil {
		return errRunEnded
	}
	if expect != nil && !expect(run) {
		return errStateChanged
	}
	raw := run.Scenario
	if run.TaskID != "" {
		t, err := a.db.Task(run.TaskID)
		if err != nil {
			return err
		}
		v, err := a.db.Version(run.TaskID, t.ActiveVersion)
		if err != nil {
			return err
		}
		run.Version, raw = v.Version, v.Scenario
	}
	s, err := scenario.Parse(raw)
	if err != nil {
		return err
	}
	var state engine.State
	if len(run.State) > 0 {
		if err := json.Unmarshal(run.State, &state); err != nil {
			return fmt.Errorf("実行の状態を読めないので、シナリオを直しても続けられません(スキップしてください): %w", err)
		}
	}
	if len(state.Frames) == 0 {
		vars, err := triggerVars(run.Trigger)
		if err != nil {
			return err
		}
		state = *engine.NewState(s, vars)
	} else if !bytes.Equal(raw, run.Scenario) {
		prev, err := scenario.Parse(run.Scenario)
		if err != nil {
			return err
		}
		if err := state.Rebase(prev, s); err != nil {
			return err
		}
	}
	if run.State, err = json.Marshal(&state); err != nil { // シナリオと、それに合わせた状態を一緒に書く
		return err
	}
	if err := os.MkdirAll(run.WorkDir, 0o700); err != nil {
		return err
	}
	run.Scenario, run.Status, run.Error, run.ErrorStep, run.WaitUntil, run.Decision = raw, store.RunRunning, "", "", nil, ""
	if err := a.db.UpdateRun(run); err != nil {
		return err
	}
	var env *engine.Env
	if ar != nil {
		env = ar.env
	}
	a.launch(run, s, &state, env)
	return nil
}

var (
	errRunEnded = errors.New("この実行は終わっています")
	errClosing  = errors.New("アプリを閉じています")
	errDeleting = errors.New("このタスクは削除しています")
)

// Cancel は実行を中止する。
func (a *App) Cancel(runID string) error {
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	if ar := a.activeFor(runID, false); ar != nil && ar.running() {
		ar.mu.Lock()
		ar.canceled = true
		ar.mu.Unlock()
		ar.stop()
		return nil
	}
	run, err := a.db.Run(runID)
	if err != nil {
		return err
	}
	if run.EndedAt != nil {
		return errRunEnded
	}
	return a.endStoppedLocked(run, store.RunCanceled, FailureSkip)
}

// endStopped は止まっている(待機中か失敗した)実行を終わらせる。
func (a *App) endStopped(run *store.Run, status, decision string) error {
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	return a.endStoppedLocked(run, status, decision)
}

func (a *App) endStoppedLocked(run *store.Run, status, decision string) error {
	if ar := a.activeFor(run.ID, false); ar != nil {
		ar.stop()
	}
	run.Status, run.Decision = status, decision
	if err := a.db.UpdateRun(run); err != nil {
		return err
	}
	a.release(run.ID, true)
	a.bus.Publish(TopicRuns, run.ID)
	a.bus.Publish(TopicChat, nil)
	return nil
}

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

// cancelTaskRuns はタスクの終わっていない実行をすべて中止する(タスクを消すとき)。
func (a *App) cancelTaskRuns(taskID string) error {
	runs, err := a.db.OpenRuns(taskID)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if err := a.Cancel(r.ID); err != nil && !errors.Is(err, errRunEnded) {
			return err
		}
	}
	return nil
}

// recoverRuns は起動したときに、前回止まった実行を続け、前回利用者に伝える前に終了した失敗を、
// 調べ終えていなければ調べ直し、調べ終えていれば伝え直す。
func (a *App) recoverRuns() error {
	// 失敗していた実行は、再開してすぐ失敗した実行と分けて先に読む(同じ失敗を二度調べない)。
	open, err := a.db.OpenRuns("")
	if err != nil {
		return err
	}
	running, err := a.db.RunsByStatus(store.RunRunning)
	if err != nil {
		return err
	}
	waiting, err := a.db.RunsByStatus(store.RunWaiting)
	if err != nil {
		return err
	}
	running, waiting = a.cancelProbes(running), a.cancelProbes(waiting)
	for _, r := range running {
		if err := a.resumeIf(r.ID, isRunning); err != nil && !errors.Is(err, errStateChanged) {
			a.failToContinue(r.ID, "前回の実行を再開できません: "+err.Error())
		}
	}
	for _, r := range open {
		if awaitingFix(r) {
			a.continueFix(r)
			continue
		}
		if r.Status != store.RunFailed || r.Decision != "" {
			continue
		}
		var rec investigationRecord
		if r.Investigation != nil && json.Unmarshal(r.Investigation, &rec) != nil {
			// 読めない調査の結果は、消して調べ直す
			if err := a.db.ClearInvestigation(r.ID); err != nil {
				a.Alert(fmt.Sprintf("タスク「%s」の実行 %s の調べた結果を読めず、調べ直すこともできません", a.taskTitle(r.TaskID), r.ID), err)
				continue
			}
			r.Investigation = nil
		}
		if r.Investigation == nil {
			id := r.ID
			a.goBackground(func(ctx context.Context) { a.investigate(ctx, id) })
		} else if posted, err := a.db.HasCard(store.CardFailure, r.ID, rec.At); err != nil {
			a.Alert(fmt.Sprintf("タスク「%s」の実行 %s が失敗しましたが、利用者に伝えたかを確かめられません", a.taskTitle(r.TaskID), r.ID), err)
		} else if !posted {
			a.reportFailure(r, rec)
		}
	}
	for _, r := range waiting {
		at := time.Now()
		if r.WaitUntil != nil {
			at = *r.WaitUntil
		}
		a.wakeAt(r.ID, at)
	}
	return nil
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

// cancelProbes は、前回の調査の単発実行を中止し(待っていた調査はもうない)、ほかの実行を返す。
func (a *App) cancelProbes(runs []*store.Run) []*store.Run {
	var rest []*store.Run
	for _, r := range runs {
		if !isProbe(r) {
			rest = append(rest, r)
		} else if err := a.endStopped(r, store.RunCanceled, ""); err != nil {
			a.Alert(fmt.Sprintf("調査のための実行 %s を中止できません", r.ID), err)
		}
	}
	return rest
}

func isProbe(r *store.Run) bool {
	var t RunTrigger
	return json.Unmarshal(r.Trigger, &t) == nil && t.Type == TriggerProbe
}

// journal は実行の状態と記録を andy.db に書く。
type journal struct {
	a   *App
	run *store.Run
}

func (j *journal) Save(st *engine.State) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := j.a.db.SaveState(j.run.ID, b); err != nil {
		return err // 保存できなかった状態を、実行の記録を書き直すときに書かない
	}
	j.run.State = b
	return nil
}

func (j *journal) Log(e engine.Event) error {
	var data json.RawMessage
	if e.Data != nil {
		data = mustJSON(e.Data)
	}
	err := j.a.db.AddEvent(j.run.ID, j.run.TaskID, store.Event{Step: e.Step, Kind: e.Kind, Message: e.Message, Data: data})
	j.a.bus.Publish(TopicRunLog, j.run.ID)
	return err
}

func (j *journal) CountSince(step string, since time.Time) (int, error) {
	return j.a.db.CountOps(j.run.TaskID, j.run.ID, step, since)
}

// RunView は実行の詳細。
type RunView struct {
	*store.Run
	TaskTitle        string        `json:"taskTitle,omitempty"`
	Events           []store.Event `json:"events"`
	CanResume        bool          `json:"canResume"`
	CanCancel        bool          `json:"canCancel"`
	AwaitingDecision bool          `json:"awaitingDecision"` // 失敗カードで対応を選ぶのを待っている
}

func (a *App) RunView(id string) (*RunView, error) {
	r, err := a.db.Run(id)
	if err != nil {
		return nil, err
	}
	v := &RunView{Run: r, CanCancel: r.EndedAt == nil, AwaitingDecision: r.Status == store.RunFailed && r.EndedAt == nil && r.Decision == ""}
	v.CanResume = v.CanCancel && r.Status != store.RunRunning
	if r.TaskID != "" {
		t, err := a.db.Task(r.TaskID)
		if err != nil && !errors.Is(err, store.ErrNotFound) { // 消したタスクの実行は、タイトルなしで見せる
			return nil, err
		}
		if t != nil {
			v.TaskTitle = t.Title
		}
	}
	v.Events, err = a.db.Events(id, 0)
	return v, err
}

// Runs は実行の一覧を新しい順に返す。taskID が空ならすべて。
func (a *App) Runs(taskID string, limit int) ([]*store.Run, error) { return a.db.Runs(taskID, limit) }

// RunEvents は実行の記録のうち、番号が after より後のもの。
func (a *App) RunEvents(id string, after int) ([]store.Event, error) { return a.db.Events(id, after) }

func isWaiting(r *store.Run) bool   { return r.Status == store.RunWaiting }
func isRunning(r *store.Run) bool   { return r.Status == store.RunRunning }
func awaitingFix(r *store.Run) bool { return r.Status == store.RunFailed && r.Decision == FailureFix }

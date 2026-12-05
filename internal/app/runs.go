package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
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
	// failureReported は、コーディネーターが頼んだ単発実行の失敗をコーディネーターに伝え終えた印。
	failureReported = "reported"
)

// activeRun は、このプロセスが持っている実行。失敗や待機の間も、ブラウザなどを開いたまま持つ。
type activeRun struct {
	mu       sync.Mutex
	env      *engine.Env
	cancel   context.CancelFunc // 実行中のときだけ
	timer    *time.Timer        // 待機中のときだけ
	shutdown bool
}

func (r *activeRun) stop(shutdown bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shutdown = r.shutdown || shutdown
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

// StartTask はタスクの有効なバージョンを実行する。file があれば作業フォルダの trigger/ に写して渡す。
func (a *App) StartTask(taskID string, trigger map[string]any, file string) (*store.Run, error) {
	t, err := a.DB.Task(taskID)
	if err != nil {
		return nil, err
	}
	if t.ActiveVersion == 0 {
		return nil, errors.New("承認済みのバージョンがないので実行できません")
	}
	v, err := a.DB.Version(taskID, t.ActiveVersion)
	if err != nil {
		return nil, err
	}
	s, err := scenario.Parse(v.Scenario)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "andy-run-")
	if err != nil {
		return nil, err
	}
	if file != "" {
		name := filepath.Base(file)
		if err := copyFile(file, filepath.Join(work, "trigger", name)); err != nil {
			os.RemoveAll(work)
			return nil, fmt.Errorf("監視フォルダのファイルを受け取れません: %w", err)
		}
		trigger["file"], trigger["name"] = "trigger/"+name, name
	}
	run := &store.Run{ID: store.NewID("r"), TaskID: taskID, Version: v.Version, Scenario: v.Scenario,
		Trigger: mustJSON(trigger), Status: store.RunRunning, BrowserVisible: t.BrowserVisible, WorkDir: work}
	if err := a.DB.CreateRun(run); err != nil {
		os.RemoveAll(work)
		return nil, err
	}
	a.launch(run, s, engine.NewState(s, map[string]any{scenario.TriggerVar: trigger}), nil)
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
		out.Close()
		return err
	}
	return out.Close()
}

// startOneShot はタスクにしないシナリオを 1 回実行する(コーディネーターが頼んだもの)。終わったらコーディネーターに伝える。
func (a *App) startOneShot(raw json.RawMessage, purpose string) (*store.Run, error) {
	return a.startScenario(raw, map[string]any{"type": triggerOneShot, "purpose": purpose})
}

// triggerOneShot は、コーディネーターが頼んだ単発実行の印。
const triggerOneShot = "oneshot"

// RunScenario は、利用者が渡したシナリオを 1 回実行し、終わるまで待つ(CLI の run)。
func (a *App) RunScenario(ctx context.Context, raw json.RawMessage) (*store.Run, error) {
	if _, rep := a.Check(raw, nil); !rep.OK() {
		return nil, &ProblemsError{rep}
	}
	run, err := a.startScenario(raw, map[string]any{"type": "manual"})
	if err != nil {
		return nil, err
	}
	done := make(chan struct{}, 1)
	unsub := a.Bus.Subscribe(func(topic string, data any) {
		if topic == TopicRuns && data == run.ID {
			select {
			case done <- struct{}{}:
			default:
			}
		}
	})
	defer unsub()
	for {
		r, err := a.DB.Run(run.ID)
		if err != nil {
			return nil, err
		}
		if r.EndedAt != nil && !a.activeRunningOf(run.ID) {
			return r, nil
		}
		select {
		case <-ctx.Done():
			_ = a.Cancel(run.ID)
			return r, ctx.Err()
		case <-done:
		case <-time.After(time.Second):
		}
	}
}

func (a *App) activeRunningOf(id string) bool {
	ar := a.activeOf(id)
	return ar != nil && ar.running()
}

func (a *App) startScenario(raw json.RawMessage, trigger map[string]any) (*store.Run, error) {
	s, err := scenario.Parse(raw)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "andy-run-")
	if err != nil {
		return nil, err
	}
	run := &store.Run{ID: store.NewID("r"), Scenario: raw, Trigger: mustJSON(trigger), Status: store.RunRunning, WorkDir: work}
	if err := a.DB.CreateRun(run); err != nil {
		os.RemoveAll(work)
		return nil, err
	}
	a.launch(run, s, engine.NewState(s, map[string]any{scenario.TriggerVar: trigger}), nil)
	return run, nil
}

// launch は実行を始める(再開も)。env が nil なら新しく作る。
func (a *App) launch(run *store.Run, s *scenario.Scenario, state *engine.State, env *engine.Env) {
	if env == nil {
		env = &engine.Env{RunID: run.ID, TaskID: run.TaskID, WorkDir: run.WorkDir, BrowserVisible: run.BrowserVisible, Services: services{a}}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.mu.Lock()
	ar := a.active[run.ID]
	if ar == nil {
		ar = &activeRun{}
		a.active[run.ID] = ar
	}
	a.mu.Unlock()
	ar.mu.Lock()
	ar.env, ar.cancel = env, cancel
	if ar.timer != nil {
		ar.timer.Stop()
		ar.timer = nil
	}
	ar.mu.Unlock()
	a.Bus.Publish(TopicRuns, run.ID)
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		m := &engine.Machine{Scenario: s, Ops: a.Ops, State: state, Journal: &journal{a: a, run: run}, Env: env}
		out := m.Run(ctx)
		cancel()
		a.finish(ar, run, out)
	}()
}

func (a *App) finish(ar *activeRun, run *store.Run, out engine.Outcome) {
	ar.mu.Lock()
	ar.cancel = nil
	shutdown := ar.shutdown
	ar.mu.Unlock()
	defer a.Bus.Publish(TopicRuns, run.ID)
	if shutdown && out.Status == engine.Canceled {
		// アプリを閉じただけなので、次に起動したときに止まった位置から続ける。
		a.release(run.ID, false)
		return
	}
	run.Status, run.ErrorStep, run.Error, run.WaitUntil, run.Output = string(out.Status), out.Step, out.Error, nil, nil
	if out.Status == engine.Succeeded {
		run.Output = mustJSON(out.Output)
	}
	if out.Status == engine.Waiting {
		w := out.WaitUntil
		run.WaitUntil = &w
	}
	if out.Status == engine.Failed && run.TaskID == "" {
		run.Decision = failureReported
	}
	if err := a.DB.FinishRun(run); err != nil {
		a.log.Error("実行の結果を保存できません", "run", run.ID, "err", err)
	}
	switch out.Status {
	case engine.Succeeded, engine.Canceled:
		a.release(run.ID, true)
	case engine.Waiting:
		a.wakeAt(run.ID, out.WaitUntil)
	case engine.Failed:
		if run.TaskID == "" {
			a.release(run.ID, true)
		} else {
			a.goBackground(func(ctx context.Context) { a.investigate(ctx, run.ID) })
		}
	}
	var trig struct{ Type string }
	if json.Unmarshal(run.Trigger, &trig); trig.Type == triggerOneShot {
		a.reportOneShot(run, out)
	}
}

// release は実行を手放す。done なら作業フォルダも消す。
func (a *App) release(runID string, done bool) {
	a.mu.Lock()
	ar := a.active[runID]
	delete(a.active, runID)
	a.mu.Unlock()
	if ar != nil && ar.env != nil {
		ar.env.Close()
	}
	if done {
		if r, err := a.DB.Run(runID); err == nil && r.WorkDir != "" {
			os.RemoveAll(r.WorkDir)
		}
	}
}

// wakeAt は待機している実行を、時刻になったら再開する。
func (a *App) wakeAt(runID string, at time.Time) {
	a.mu.Lock()
	ar := a.active[runID]
	if ar == nil {
		ar = &activeRun{}
		a.active[runID] = ar
	}
	a.mu.Unlock()
	ar.mu.Lock()
	defer ar.mu.Unlock()
	if ar.timer != nil {
		ar.timer.Stop()
	}
	ar.timer = time.AfterFunc(time.Until(at), func() {
		if err := a.Resume(runID); err != nil {
			a.log.Error("待機していた実行を再開できません", "run", runID, "err", err)
		}
	})
}

// Resume は止まった実行を、止まった位置から続ける。タスクの実行は、いま有効なバージョンのシナリオで続ける。
func (a *App) Resume(runID string) error {
	if a.ctx.Err() != nil {
		return errors.New("終了しています")
	}
	a.mu.Lock()
	ar := a.active[runID]
	a.mu.Unlock()
	if ar != nil && ar.running() {
		return errors.New("この実行は動いています")
	}
	run, err := a.DB.Run(runID)
	if err != nil {
		return err
	}
	switch run.Status {
	case store.RunRunning, store.RunWaiting:
	case store.RunFailed:
		if run.Decision != "" && run.Decision != FailureFix {
			return errors.New("この実行は終わっています")
		}
	default:
		return errors.New("この実行は終わっています")
	}
	raw := run.Scenario
	if run.TaskID != "" {
		t, err := a.DB.Task(run.TaskID)
		if err != nil {
			return err
		}
		v, err := a.DB.Version(run.TaskID, t.ActiveVersion)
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
	if err := json.Unmarshal(run.State, &state); err != nil || len(state.Frames) == 0 {
		var trig map[string]any
		_ = json.Unmarshal(run.Trigger, &trig)
		state = *engine.NewState(s, map[string]any{scenario.TriggerVar: trig})
	}
	if err := os.MkdirAll(run.WorkDir, 0o700); err != nil {
		return err
	}
	run.Scenario, run.Status, run.Error, run.ErrorStep, run.WaitUntil, run.Decision = raw, store.RunRunning, "", "", nil, ""
	if err := a.DB.FinishRun(run); err != nil {
		return err
	}
	if err := a.DB.SetDecision(run.ID, ""); err != nil {
		return err
	}
	var env *engine.Env
	if ar != nil {
		env = ar.env
	}
	a.launch(run, s, &state, env)
	return nil
}

// Cancel は実行を中止する。
func (a *App) Cancel(runID string) error {
	a.mu.Lock()
	ar := a.active[runID]
	a.mu.Unlock()
	if ar != nil && ar.running() {
		ar.stop(false)
		return nil
	}
	run, err := a.DB.Run(runID)
	if err != nil {
		return err
	}
	if run.EndedAt != nil {
		return errors.New("この実行は終わっています")
	}
	return a.endStopped(run, store.RunCanceled, FailureSkip)
}

// endStopped は止まっている(待機中か失敗した)実行を終わらせる。
func (a *App) endStopped(run *store.Run, status, decision string) error {
	if ar := a.activeOf(run.ID); ar != nil {
		ar.stop(false)
	}
	run.Status, run.Decision = status, decision
	if err := a.DB.SetDecision(run.ID, decision); err != nil {
		return err
	}
	if err := a.DB.FinishRun(run); err != nil {
		return err
	}
	a.release(run.ID, true)
	a.Bus.Publish(TopicRuns, run.ID)
	a.Bus.Publish(TopicChat, nil)
	return nil
}

func (a *App) activeOf(runID string) *activeRun {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.active[runID]
}

// DecideFailure は失敗カードのボタンを押したときの処理。
func (a *App) DecideFailure(runID, decision string) error {
	run, err := a.DB.Run(runID)
	if err != nil {
		return err
	}
	if run.Status != store.RunFailed || run.Decision != "" {
		return errors.New("この失敗はすでに対応が決まっています")
	}
	switch decision {
	case FailureFix:
		if err := a.DB.SetDecision(runID, FailureFix); err != nil {
			return err
		}
		a.Bus.Publish(TopicChat, nil)
		a.Bus.Publish(TopicRuns, runID)
		a.coord.wake(fixRequest(run))
		return nil
	case FailureSkip:
		return a.endStopped(run, store.RunCanceled, FailureSkip)
	case FailureDisable:
		if err := a.DB.SetEnabled(run.TaskID, false); err != nil {
			return err
		}
		a.Bus.Publish(TopicTasks, run.TaskID)
		return a.endStopped(run, store.RunCanceled, FailureDisable)
	}
	return fmt.Errorf("失敗への対応 %q はありません", decision)
}

// versionActivated は、タスクの有効なバージョンが変わったときに、修正を待っていた実行を新しいバージョンで再開する。
func (a *App) versionActivated(taskID string) {
	runs, err := a.DB.RunsByStatus(store.RunFailed)
	if err != nil {
		a.log.Error("修正を待つ実行を探せません", "err", err)
		return
	}
	for _, r := range runs {
		if r.TaskID == taskID && r.Decision == FailureFix {
			if err := a.Resume(r.ID); err != nil {
				a.log.Error("修正した実行を再開できません", "run", r.ID, "err", err)
			}
		}
	}
	a.Bus.Publish(TopicTasks, taskID)
}

// cancelTaskRuns はタスクの終わっていない実行をすべて中止する(タスクを消すとき)。
func (a *App) cancelTaskRuns(taskID string) {
	for _, st := range []string{store.RunRunning, store.RunWaiting, store.RunFailed} {
		runs, _ := a.DB.RunsByStatus(st)
		for _, r := range runs {
			if r.TaskID == taskID && r.EndedAt == nil {
				_ = a.Cancel(r.ID)
			}
		}
	}
}

// recoverRuns は起動したときに、前回止まった実行を続ける。
func (a *App) recoverRuns() error {
	running, err := a.DB.RunsByStatus(store.RunRunning)
	if err != nil {
		return err
	}
	for _, r := range running {
		if err := a.Resume(r.ID); err != nil {
			a.log.Error("前回の実行を再開できません", "run", r.ID, "err", err)
			r.Status, r.Error = store.RunFailed, "前回の実行を再開できません: "+err.Error()
			_ = a.DB.FinishRun(r)
		}
	}
	waiting, err := a.DB.RunsByStatus(store.RunWaiting)
	if err != nil {
		return err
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
	j.run.State = b
	return j.a.DB.SaveState(j.run.ID, b)
}

func (j *journal) Log(e engine.Event) error {
	var data json.RawMessage
	if e.Data != nil {
		data = mustJSON(e.Data)
	}
	err := j.a.DB.AddEvent(j.run.ID, j.run.TaskID, store.Event{Step: e.Step, Kind: e.Kind, Message: e.Message, Data: data})
	j.a.Bus.Publish(TopicRuns, j.run.ID)
	return err
}

func (j *journal) CountSince(step string, since time.Time) (int, error) {
	return j.a.DB.CountOps(j.run.TaskID, j.run.ID, step, since)
}

// Runs は実行の一覧を新しい順に返す(シナリオは省く)。taskID が空ならすべて。
func (a *App) Runs(taskID string, limit int) ([]*store.Run, error) {
	runs, err := a.DB.Runs(taskID, limit)
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		r.Scenario = nil
	}
	if runs == nil {
		runs = []*store.Run{}
	}
	return runs, nil
}

// RunView は実行の詳細。
type RunView struct {
	*store.Run
	TaskTitle string        `json:"taskTitle,omitempty"`
	Events    []store.Event `json:"events"`
}

func (a *App) RunView(id string) (*RunView, error) {
	r, err := a.DB.Run(id)
	if err != nil {
		return nil, err
	}
	v := &RunView{Run: r}
	if t, err := a.DB.Task(r.TaskID); err == nil {
		v.TaskTitle = t.Title
	}
	v.Events, err = a.DB.Events(id)
	return v, err
}

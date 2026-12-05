package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// RunSummary は実行の概要。
type RunSummary struct {
	ID   string `json:"id"`
	Task string `json:"task"`
	// Version は始めたタスクの版。
	Version string `json:"version"`
	// Trial なら試しに動かした実行。
	Trial bool `json:"trial,omitempty"`
	// Automatic なら自動の起動(日時かフォルダの見張り)で始めた実行。
	Automatic bool        `json:"automatic,omitempty"`
	State     store.State `json:"state"`
	// WaitUntil は、待つステップで待っているときの、待ち終えて続きを動かす日時。
	WaitUntil *time.Time      `json:"waitUntil,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
	Created   time.Time       `json:"createdAt"`
	Updated   time.Time       `json:"updatedAt"`
}

func summary(r store.Run) RunSummary {
	out := RunSummary{ID: r.ID, Task: r.Task, Version: r.Version, Trial: r.Trial, Automatic: r.Automatic, State: r.State,
		Error: r.Error, Created: r.Created, Updated: r.Updated}
	if !r.WaitUntil.IsZero() {
		out.WaitUntil = &r.WaitUntil
	}
	return out
}

// startedBy は実行を始めたきっかけ。
type startedBy int

const (
	// manual は人かコーディネーターが頼んで始めた実行。
	manual startedBy = iota
	// trial は承認の前などに試しに動かす実行。
	trial
	// automatic は自動の起動(日時かフォルダの見張り)で始めた実行。
	automatic
)

// runSet は裏で動いている実行。
type runSet struct {
	mu     sync.Mutex
	active map[string]*active
}

// active は動いている実行。
type active struct {
	cancel context.CancelFunc
	// cancelled なら、利用者が止めた。
	cancelled bool
	done      chan struct{}
}

// add は実行を動いているものに加える。すでに動いていれば false。
func (rs *runSet) add(id string, a *active) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if _, ok := rs.active[id]; ok {
		return false
	}
	if rs.active == nil {
		rs.active = map[string]*active{}
	}
	rs.active[id] = a
	return true
}

// remove は実行を動いているものから外し、利用者が止めたかを返す。
func (rs *runSet) remove(id string) (cancelled bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	cancelled = rs.active[id].cancelled
	delete(rs.active, id)
	return cancelled
}

// cancel は動いている実行を止め始める。動いていなければ nil。
func (rs *runSet) cancel(id string) *active {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	a, ok := rs.active[id]
	if ok {
		a.cancelled = true
		a.cancel()
	}
	return a
}

// Start は承認済みのタスクを引数を渡して動かし始め、実行 ID を返す。params が nil なら自動の起動の引数を使う。
// 引数の誤りは本文の params の位置付きの diag.List で返す。
func (s *Service) Start(ctx context.Context, name string, params map[string]any) (string, error) {
	return s.startTask(ctx, name, params, manual)
}

// startTask は承認済みのタスクを動かし始める。
func (s *Service) startTask(ctx context.Context, name string, params map[string]any, o startedBy) (string, error) {
	d, err := s.store.Document(ctx, store.Tasks, name)
	if err != nil {
		return "", fmt.Errorf("承認済みのタスク %s が%w", name, err)
	}
	return s.startRun(ctx, d, params, o)
}

// Trial はタスクを試しに動かし始め、実行 ID を返す。承認を待つ下書きがあればそれを、なければ承認済みの版を動かす。
// params が nil でフォルダを見張るタスクなら、見張るフォルダでいちばん新しいファイルを渡す。
// 作業フォルダの外に何かを残しうる操作は動かさない(runner.Runner.Trial)。
func (s *Service) Trial(ctx context.Context, name string, params map[string]any) (string, error) {
	d, err := s.store.Document(ctx, store.Drafts, name)
	if errors.Is(err, ErrNotFound) {
		d, err = s.store.Document(ctx, store.Tasks, name)
	}
	if err != nil {
		return "", fmt.Errorf("タスク %s が%w", name, err)
	}
	if params == nil {
		t, err := s.load(d)
		if err != nil {
			return "", err
		}
		if t.Trigger != nil && t.Trigger.Watch != nil {
			return s.trialWatched(ctx, d, t.Trigger)
		}
	}
	return s.startRun(ctx, d, params, trial)
}

func (s *Service) startRun(ctx context.Context, d store.Document, params map[string]any, o startedBy) (string, error) {
	r, err := s.newRun(d, params, o)
	if err != nil {
		return "", err
	}
	if err := s.store.CreateRun(ctx, r); err != nil {
		return "", err
	}
	s.begin(ctx, r)
	return r.ID, nil
}

// newRun はタスクの版 d の実行を、置かずに作る。
func (s *Service) newRun(d store.Document, params map[string]any, o startedBy) (store.Run, error) {
	t, err := s.load(d)
	if err != nil {
		return store.Run{}, err
	}
	return newRunOf(t, d.Name, d.Version, params, o)
}

// newRunOf は、読んだタスク t(名前 name、版 version)の実行を、置かずに作る。
func newRunOf(t *scenario.Task, name, version string, params map[string]any, o startedBy) (store.Run, error) {
	if params == nil && t.Trigger != nil {
		params = t.Trigger.Args
	}
	if params == nil {
		params = map[string]any{}
	}
	if errs := scenario.CheckParams(t.Scenario, params, "/params"); len(errs) > 0 {
		return store.Run{}, errs
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return store.Run{}, err
	}
	return store.Run{ID: rand.Text(), Task: name, Version: version, Body: t.Raw, Params: rawParams,
		Trial: o == trial, Automatic: o == automatic, State: store.Running}, nil
}

// begin は置いた実行を動かし始める。
func (s *Service) begin(ctx context.Context, r store.Run) {
	s.publish(ctx, r.ID, runner.Event{Type: "state", State: string(store.Running)})
	s.launch(r)
}

// RunError は実行のエラー。Path は止まったステップのシナリオの中の位置。
// Key は、外に影響が残る操作が動いたか分からないまま止まったときの記録のキーで、ResolveEffect に渡す。
type RunError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
	Key     string `json:"key,omitempty"`
}

func runError(err error) RunError {
	re := RunError{Message: err.Error()}
	var se *runner.StepError
	if errors.As(err, &se) {
		re.Path = se.Path
	}
	var interrupted *runner.Interrupted
	if errors.As(err, &interrupted) {
		re.Key = interrupted.Key
	}
	return re
}

// launch は実行を裏で動かす。同じ実行を同時には動かさない。
func (s *Service) launch(r store.Run) {
	ctx, cancel := context.WithCancel(s.ctx)
	a := &active{cancel: cancel, done: make(chan struct{})}
	if !s.runs.add(r.ID, a) {
		cancel()
		return
	}
	s.wg.Go(func() {
		defer close(a.done)
		defer cancel()
		output, pages, err := s.execute(ctx, r, false)
		cancelled := s.runs.remove(r.ID)
		if err != nil && !cancelled && s.ctx.Err() != nil {
			// 終了するときは running のまま残し、次に開いたときに続ける
			return
		}
		// 終了の処理は実行の文脈が切れても最後まで行う
		s.finish(context.WithoutCancel(ctx), r, output, pages, err, cancelled)
	})
}

// slot は、1 つの実行が同時に動かす実行の数の上限のうちの 1 つを数えているか。
type slot struct {
	slots chan struct{}
	held  bool
}

// acquire は、動いている実行が上限より少なくなるまで待ち、1 つ数える。
func (sl *slot) acquire(ctx context.Context) error {
	select {
	case sl.slots <- struct{}{}:
		sl.held = true
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release は数えていれば 1 つ減らす。
func (sl *slot) release() {
	if sl.held {
		<-sl.slots
		sl.held = false
	}
}

// wait は実行 run の待つステップで until まで待つ。待つ間は待ち終わる日時を置いて知らせる。
// 数日待つこともあるので、待つ間は sl を返してほかの実行に順番を譲る。
func (s *Service) wait(ctx context.Context, run string, sl *slot, until time.Time) error {
	bg := context.WithoutCancel(ctx)
	s.setWaitUntil(bg, run, until)
	sl.release()
	err := s.sleep(ctx, until)
	if err == nil {
		err = sl.acquire(ctx)
	}
	if err == nil {
		s.setWaitUntil(bg, run, time.Time{})
	}
	return err
}

func (s *Service) setWaitUntil(ctx context.Context, run string, until time.Time) {
	if err := s.store.SetWaitUntil(ctx, run, until); err != nil {
		s.log.Error("待ち終わる日時を保存できません", "run", run, "error", err)
		return
	}
	event := runner.Event{Type: "wait"}
	if !until.IsZero() {
		event.Until = &until
	}
	s.publish(ctx, run, event)
}

// finish は止まった実行の結果を保存して知らせ、失敗なら調べ始め、続きから動くことがなければ作業フォルダを消す。
// 終わり切った実行は、利用者が止めていても、サービスを閉じる途中でも done にする。
// 自動の起動で始めた実行が終わり切ったら、結果を会話に足す。
func (s *Service) finish(ctx context.Context, r store.Run, output any, pages map[string]string, err error, cancelled bool) {
	event := runner.Event{Type: "state"}
	var rawOutput, rawErr json.RawMessage
	var re RunError
	if err == nil {
		event.State = string(store.Done)
		rawOutput, err = json.Marshal(output)
	}
	switch {
	case err == nil:
	case cancelled:
		event.State = string(store.Cancelled)
	default:
		re = runError(err)
		event.State, event.Path, event.Key, event.Error = string(store.Failed), re.Path, re.Key, re.Message
		rawErr, _ = json.Marshal(re)
	}
	state := store.State(event.State)
	var chat []json.RawMessage
	if state == store.Done && r.Automatic && s.report != nil {
		if msg, err := s.report(r.Task, r.ID); err != nil {
			s.log.Error("実行の結果を会話にできません", "run", r.ID, "error", err)
		} else {
			chat = append(chat, msg)
		}
	}
	if err := s.store.Transition(ctx, r.ID, []store.State{store.Running}, state, rawOutput, rawErr, chat...); err != nil {
		s.log.Error("実行の結果を保存できません", "run", r.ID, "error", err)
		return
	}
	s.publish(ctx, r.ID, event)
	if len(chat) > 0 {
		s.publish(ctx, r.ID, runner.Event{Type: "report"})
	}
	s.log.Info("実行が終わりました", "run", r.ID, "task", r.Task, "state", state)
	// 試しに動かした実行は、承認の前に人がその場で結果を見るので調べも知らせもしない
	if state == store.Failed && !r.Trial {
		s.notice(Notice{Kind: NoticeFailed, Task: r.Task, Run: r.ID, Message: re.Message})
		s.startInvestigation(ctx, r, re, pages)
	}
	if !resumable(state) {
		if err := s.removeFiles(r.ID); err != nil {
			s.log.Warn("作業フォルダを消せません", "run", r.ID, "error", err)
		}
	}
}

// execute は、同時に動かす実行の数の上限に空きができるのを待ってから、実行を動かす。失敗したとき(inspect なら終わったときにいつも)は、調べる材料として開いていたもの(ブラウザのページなど)の様子も返す。
func (s *Service) execute(ctx context.Context, r store.Run, inspect bool) (any, map[string]string, error) {
	sl := &slot{slots: s.slots}
	if err := sl.acquire(ctx); err != nil {
		return nil, nil, err
	}
	defer sl.release()
	sc, err := scenario.Load(r.Body, s.catalog)
	if err != nil {
		return nil, nil, err
	}
	var params map[string]any
	if err := json.Unmarshal(r.Params, &params); err != nil {
		return nil, nil, err
	}
	workdir := s.workdir(r.ID)
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return nil, nil, err
	}
	journal, err := s.store.OpenJournal(ctx, r.ID)
	if err != nil {
		return nil, nil, err
	}
	env := &op.Env{RunID: r.ID, Workdir: root, Origins: sc.Origins, Secrets: s.secrets, Settings: settings, StateDir: s.stateDir(r.ID),
		Artifacts: runArtifacts{s: s, run: r.ID, task: r.Task}, Values: values{s}}
	defer func() {
		if err := env.Close(); err != nil {
			s.log.Warn("操作の後片付けに失敗しました", "run", r.ID, "error", err)
		}
	}()
	run := &runner.Runner{
		Scenario: sc,
		Journal:  journal,
		Env:      env,
		Trial:    r.Trial,
		Event:    func(e runner.Event) { s.publish(context.WithoutCancel(ctx), r.ID, e) },
		Sleep:    func(ctx context.Context, until time.Time) error { return s.wait(ctx, r.ID, sl, until) },
	}
	output, err := run.Run(ctx, params)
	var pages map[string]string
	if ctx.Err() == nil && (inspect || err != nil && s.needsEvidence(ctx, r, err)) {
		pages = env.Inspect(ctx)
	}
	return output, pages, err
}

// Runs は実行を新しい順に返す。task が空でなければ、そのタスクの実行だけ。
func (s *Service) Runs(ctx context.Context, task string) ([]RunSummary, error) {
	runs, err := s.store.Runs(ctx, store.RunFilter{Task: task})
	if err != nil {
		return nil, err
	}
	out := make([]RunSummary, len(runs))
	for i, r := range runs {
		out[i] = summary(r)
	}
	return out, nil
}

// RunDetail は実行と、始めたときのシナリオと引数の写しと、記録。
type RunDetail struct {
	RunSummary
	Scenario json.RawMessage            `json:"scenario"`
	Params   json.RawMessage            `json:"params"`
	Output   json.RawMessage            `json:"output,omitempty"`
	Journal  map[string]json.RawMessage `json:"journal"`
	// Artifacts は実行が残したアーティファクト。実行が消えても残る。
	Artifacts []Artifact `json:"artifacts"`
}

// Run は実行を返す。
func (s *Service) Run(ctx context.Context, id string) (RunDetail, error) {
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return RunDetail{}, fmt.Errorf("実行 %s が%w", id, err)
	}
	journal, err := s.store.OpenJournal(ctx, id)
	if err != nil {
		return RunDetail{}, err
	}
	artifacts, err := s.Artifacts(ctx, store.ArtifactFilter{Run: id})
	if err != nil {
		return RunDetail{}, err
	}
	return RunDetail{RunSummary: summary(r), Scenario: r.Body, Params: r.Params, Output: r.Output, Journal: journal.Entries(), Artifacts: artifacts}, nil
}

// RunExists は実行があるかを確かめる。なければ ErrNotFound。
func (s *Service) RunExists(ctx context.Context, id string) error {
	if _, err := s.store.RunState(ctx, id); err != nil {
		return fmt.Errorf("実行 %s が%w", id, err)
	}
	return nil
}

func (s *Service) transitionError(id string, err error) error {
	if errors.Is(err, store.ErrState) {
		return fmt.Errorf("実行 %s は今の状態では続けられません: %w", id, ErrConflict)
	}
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("実行 %s が%w", id, err)
	}
	return err
}

// Resume は失敗したか止めた実行を記録から続ける。
func (s *Service) Resume(ctx context.Context, id string) error {
	if err := s.store.Transition(ctx, id, []store.State{store.Failed, store.Cancelled}, store.Running, nil, nil); err != nil {
		return s.transitionError(id, err)
	}
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return err
	}
	s.publish(ctx, id, runner.Event{Type: "state", State: string(store.Running)})
	s.launch(r)
	return nil
}

// Skip は失敗したか止めた実行を、続けずに見送る。続きに使う作業フォルダと状態は消す。
// 止まった理由のエラーは残す。
func (s *Service) Skip(ctx context.Context, id string) error {
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return fmt.Errorf("実行 %s が%w", id, err)
	}
	if err := s.store.Transition(ctx, id, []store.State{store.Failed, store.Cancelled}, store.Skipped, nil, r.Error); err != nil {
		return s.transitionError(id, err)
	}
	s.publish(ctx, id, runner.Event{Type: "state", State: string(store.Skipped)})
	if err := s.removeFiles(id); err != nil {
		s.log.Warn("作業フォルダを消せません", "run", id, "error", err)
	}
	return nil
}

// DeleteRun は止まっている実行を、記録・経過・状態ごと消す。
func (s *Service) DeleteRun(ctx context.Context, id string) error {
	err := s.deleteRun(ctx, id)
	switch {
	case errors.Is(err, store.ErrState):
		return fmt.Errorf("実行 %s は動いているので消せません: %w", id, ErrConflict)
	case errors.Is(err, ErrNotFound):
		return fmt.Errorf("実行 %s が%w", id, err)
	}
	return err
}

func (s *Service) deleteRun(ctx context.Context, id string) error {
	if err := s.store.DeleteRun(ctx, id); err != nil {
		return err
	}
	return s.removeFiles(id)
}

// Cancel は動いている実行を止める。止めた実行は Resume で続けられる。
func (s *Service) Cancel(ctx context.Context, id string) error {
	if err := s.RunExists(ctx, id); err != nil {
		return err
	}
	a := s.runs.cancel(id)
	if a == nil {
		return fmt.Errorf("実行 %s は動いていません: %w", id, ErrConflict)
	}
	<-a.done
	return nil
}

// ResolveEffect は、外に影響が残る操作が動いたか分からないまま止まった記録を直す。
// done なら動いたとして扱い、そうでなければ次に動かし直す。
func (s *Service) ResolveEffect(ctx context.Context, id, key string, done bool) error {
	state, err := s.store.RunState(ctx, id)
	if err != nil {
		return fmt.Errorf("実行 %s が%w", id, err)
	}
	if state == store.Running {
		return fmt.Errorf("実行 %s は動いています: %w", id, ErrConflict)
	}
	journal, err := s.store.OpenJournal(ctx, id)
	if err != nil {
		return err
	}
	err = runner.ResolveEffect(journal, key, done)
	if errors.Is(err, runner.ErrNotInterrupted) {
		return diag.List{{Path: "/key", Message: err.Error()}}
	}
	return err
}

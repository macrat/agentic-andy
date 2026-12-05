// Package service は常駐して、タスクの下書き・承認・起動と、実行の再開・記録を受け持つ。
// GUI と CLI は api パッケージの HTTP API を通して、コーディネーターは直接これを使う。
package service

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/origin"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

var (
	// ErrNotFound は指したものがないこと。
	ErrNotFound = store.ErrNotFound
	// ErrConflict は今の状態ではできないこと。
	ErrConflict = errors.New("今の状態ではできません")
)

// Options はサービスの作り方。
type Options struct {
	// Dir はデータを置くフォルダ。andy.db と、実行ごとの状態 runs/ とアーティファクト artifacts/ を置く。
	Dir string
	// TempDir は実行ごとの作業フォルダを置くフォルダ。中のものは、終わったか消えた実行のものなら開いたときに消すので、
	// データのフォルダごとに分け、ほかのものを置かない。空なら OS の一時ファイルのフォルダの中に、データのフォルダごとに作る。
	TempDir string
	Secrets secrets.Store
	// Families はシナリオで使える操作の種類。
	Families []op.Family
	Logger   *slog.Logger
	// Sleep は待つステップの待ち方。nil なら実時間で待つ。テストで差し替える。
	Sleep func(ctx context.Context, until time.Time) error
	// WatchInterval は、タスクが見張るフォルダのファイルを数える間隔。ゼロなら 5 秒。
	// 書き込みが落ち着いたと見るのは、続けて 2 回数えて変わらなかったとき。
	WatchInterval time.Duration
	// Investigate は失敗した実行を調べる。nil なら調べない。
	Investigate func(ctx context.Context, in investigate.Input) (investigate.Report, error)
	// Announce は終わった調査を、コーディネーターとの会話に足す発言(利用者に直すかを聞くもの)にする。
	// 同じ失敗を前に調べていて結果を使い回したとき(RepeatOf がある)にも呼ぶ。nil なら会話に足さない。
	Announce func(v Investigation) (json.RawMessage, error)
}

// retention は保持期間の設定の節。
type retention struct {
	family op.Family
	days   int
}

func newRetention(section string, days int, description string) retention {
	return retention{days: days, family: op.Family{
		Section: section,
		SettingsSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"retentionDays": map[string]any{"type": "integer", "minimum": 1, "default": days, "description": description},
			},
		},
	}}
}

var (
	runRetention = newRetention("runs", 30,
		"止まった実行を、最後に状態が変わってから残す日数。過ぎると記録・経過・状態ごと消す(アーティファクトは残す)")
	artifactRetention = newRetention("artifacts", 365, "アーティファクトを、作ってから残す日数。過ぎると消す")
)

// Days は設定の保持期間の日数。設定になければ既定値。
func (r retention) Days(settings map[string]json.RawMessage) int {
	var v struct {
		RetentionDays int `json:"retentionDays"`
	}
	if raw, ok := settings[r.family.Section]; ok && json.Unmarshal(raw, &v) == nil && v.RetentionDays > 0 {
		return v.RetentionDays
	}
	return r.days
}

// sweepInterval は古い実行を消しに行く間隔。
const sweepInterval = time.Hour

// Service は常駐するサービス。
type Service struct {
	dir     string
	tempDir string
	store   *store.Store
	secrets secrets.Store
	catalog *op.Catalog
	schema  map[string]any
	log     *slog.Logger
	sleep   func(ctx context.Context, until time.Time) error
	cron    *cron.Cron

	investigator func(ctx context.Context, in investigate.Input) (investigate.Report, error)
	announcer    func(v Investigation) (json.RawMessage, error)
	// investigations は動いている調査の数を maxInvestigations までに抑える。
	investigations chan struct{}

	watchInterval time.Duration

	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu     sync.Mutex
	loaded map[string]*scenario.Task
	runs   map[string]*active
	// triggers は、承認済みのタスクごとの、自動の起動を止める関数。
	triggers    map[string]func()
	subscribers map[chan struct{}]struct{}
	paused      atomic.Bool
}

type active struct {
	cancel    context.CancelFunc
	cancelled bool
	done      chan struct{}
}

// Open はサービスを作る。終わっていなかった実行を続きから動かし、終わっていなかった調査を調べ直し、
// 有効なタスクの自動の起動を設定する。
func Open(opts Options) (*Service, error) {
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tempDir := opts.TempDir
	if tempDir == "" {
		sum := sha256.Sum256([]byte(dir))
		tempDir = filepath.Join(os.TempDir(), "agentic-andy-"+hex.EncodeToString(sum[:6]))
	}
	if err := privateDir(tempDir); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "andy.db"))
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, stop := context.WithCancel(context.Background())
	catalog := op.NewCatalog(append(slices.Clone(opts.Families), runRetention.family, artifactRetention.family)...)
	s := &Service{
		dir:     dir,
		tempDir: tempDir,
		store:   st,
		secrets: opts.Secrets,
		catalog: catalog,
		schema:  scenario.Schema(catalog),
		log:     logger,
		sleep:   opts.Sleep,

		investigator:   opts.Investigate,
		announcer:      opts.Announce,
		investigations: make(chan struct{}, maxInvestigations),
		cron:           cron.New(cron.WithParser(scenario.CronParser)),
		ctx:            ctx,
		stop:           stop,
		loaded:         map[string]*scenario.Task{},
		runs:           map[string]*active{},
		triggers:       map[string]func(){},
		subscribers:    map[chan struct{}]struct{}{},

		watchInterval: cmp.Or(opts.WatchInterval, 5*time.Second),
	}
	if err := s.tidy(ctx); err != nil {
		st.Close()
		return nil, err
	}
	paused, err := st.Flag(ctx, pausedFlag)
	if err != nil {
		st.Close()
		return nil, err
	}
	s.paused.Store(paused)
	running, err := st.Runs(ctx, store.RunFilter{States: []store.State{store.Running}})
	if err != nil {
		st.Close()
		return nil, err
	}
	for _, r := range running {
		full, err := st.Run(ctx, r.ID)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.launch(full)
	}
	if s.investigator != nil {
		pending, err := st.PendingInvestigations(ctx)
		if err != nil {
			s.Close()
			return nil, err
		}
		for _, run := range pending {
			s.investigate(run)
		}
	}
	tasks, err := st.Documents(ctx, store.Tasks)
	if err != nil {
		s.Close()
		return nil, err
	}
	for _, d := range tasks {
		s.schedule(d, false)
	}
	s.cron.Start()
	s.wg.Go(s.sweepLoop)
	return s, nil
}

// privateDir は、自分だけが使えるフォルダ d を用意する。
// 一時ファイルのフォルダはほかの利用者と共有のことがあるので、ほかの人が先に作ったものや別の場所へのリンクは使わない。
func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(d)
	if err != nil {
		return err
	}
	if !info.IsDir() || !ownedByMe(info) {
		return fmt.Errorf("自分のものではないフォルダは使えません: %s", d)
	}
	return nil
}

// workdir は実行の作業フォルダ。ファイル操作はこの中に限る。
func (s *Service) workdir(run string) string { return filepath.Join(s.tempDir, run) }

// stateDir は、実行が再開のために状態(ブラウザの Cookie など)を置くフォルダ。使う操作が作る。
func (s *Service) stateDir(run string) string { return filepath.Join(s.dir, "runs", run) }

// removeFiles は実行の作業フォルダと状態を消す。
func (s *Service) removeFiles(run string) error {
	return errors.Join(os.RemoveAll(s.workdir(run)), os.RemoveAll(s.stateDir(run)))
}

// resumable は、その状態の実行が続きから動きうるか。続きに使う作業フォルダと状態は残す。
func resumable(state store.State) bool { return state != store.Done }

// tidy は、異常終了などで残った、終わったか消えた実行の作業フォルダと状態を消す。
func (s *Service) tidy(ctx context.Context) error {
	runs, err := s.store.Runs(ctx, store.RunFilter{})
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, r := range runs {
		keep[r.ID] = resumable(r.State)
	}
	var errs []error
	for _, parent := range []string{s.tempDir, filepath.Join(s.dir, "runs")} {
		entries, err := os.ReadDir(parent)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		for _, e := range entries {
			if !keep[e.Name()] {
				errs = append(errs, os.RemoveAll(filepath.Join(parent, e.Name())))
			}
		}
	}
	errs = append(errs, s.tidyArtifacts(ctx))
	return errors.Join(errs...)
}

// sweepLoop は、保持期間を過ぎた実行を開いたときと sweepInterval ごとに消す。
func (s *Service) sweepLoop() {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		if err := s.sweep(s.ctx); err != nil && s.ctx.Err() == nil {
			s.log.Error("古い実行を消せません", "error", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweep は、保持期間を過ぎた実行とアーティファクトを消す。
func (s *Service) sweep(ctx context.Context) error {
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return err
	}
	return errors.Join(s.sweepRuns(ctx, runRetention.Days(settings)), s.sweepArtifacts(ctx, artifactRetention.Days(settings)))
}

func (s *Service) sweepRuns(ctx context.Context, days int) error {
	ids, err := s.store.StoppedBefore(ctx, time.Now().AddDate(0, 0, -days))
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		// 調べてから消すまでに再開された実行は消さない
		if err := s.deleteRun(ctx, id); err != nil && !errors.Is(err, store.ErrState) {
			errs = append(errs, err)
		}
	}
	if len(ids) > 0 {
		s.log.Info("保持期間を過ぎた実行を消しました", "count", len(ids)-len(errs), "retentionDays", days)
	}
	return errors.Join(errs...)
}

func (s *Service) sweepArtifacts(ctx context.Context, days int) error {
	expired, err := s.store.Artifacts(ctx, store.ArtifactFilter{Before: time.Now().AddDate(0, 0, -days)})
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range expired {
		if err := s.DeleteArtifact(ctx, a.Run, a.Name); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	if len(expired) > 0 {
		s.log.Info("保持期間を過ぎたアーティファクトを消しました", "count", len(expired)-len(errs), "retentionDays", days)
	}
	return errors.Join(errs...)
}

// Close は自動の起動と実行を止める。実行は running のまま残り、次に開いたときに続きから動く。
func (s *Service) Close() error {
	<-s.cron.Stop().Done()
	s.stop()
	s.wg.Wait()
	return s.store.Close()
}

// Schema はタスクを書くための JSON Schema。
func (s *Service) Schema() map[string]any { return s.schema }

// load はタスクの JSON を読む。同じ版は 1 度だけ読む。
func (s *Service) load(d store.Document) (*scenario.Task, error) {
	s.mu.Lock()
	t, ok := s.loaded[d.Version]
	s.mu.Unlock()
	if ok {
		return t, nil
	}
	t, err := scenario.LoadTask(d.Body, s.catalog)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.loaded[d.Version] = t
	s.mu.Unlock()
	return t, nil
}

// Revision はタスクの 1 つの版。
type Revision struct {
	Version  string          `json:"version"`
	Scenario json.RawMessage `json:"scenario"`
	Trigger  json.RawMessage `json:"trigger,omitempty"`
	Flows    []scenario.Flow `json:"flows"`
}

func (s *Service) revision(d store.Document) (*Revision, error) {
	t, err := s.load(d)
	if err != nil {
		return nil, err
	}
	var parts struct {
		Trigger  json.RawMessage `json:"trigger"`
		Scenario json.RawMessage `json:"scenario"`
	}
	if err := json.Unmarshal(d.Body, &parts); err != nil {
		return nil, err
	}
	return &Revision{Version: d.Version, Scenario: parts.Scenario, Trigger: parts.Trigger, Flows: t.Flows()}, nil
}

// PutDraft はタスクの下書きを検証して置く。同じ名前の下書きは置き換える。誤りは diag.List で返す。
func (s *Service) PutDraft(ctx context.Context, name string, raw []byte) (*Revision, error) {
	if !scenario.NameRe.MatchString(name) {
		return nil, diag.List{{Message: "タスクの名前は小文字・数字・ハイフン: " + name}}
	}
	if _, err := scenario.LoadTask(raw, s.catalog); err != nil {
		return nil, err
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	version, err := runner.Digest(v)
	if err != nil {
		return nil, err
	}
	d := store.Document{Name: name, Body: body, Version: version}
	if err := s.store.PutDraft(ctx, d); err != nil {
		return nil, err
	}
	return s.revision(d)
}

// DeleteDraft はタスクの下書きを消す。
func (s *Service) DeleteDraft(ctx context.Context, name string) error {
	if err := s.store.DeleteDocument(ctx, store.Drafts, name); err != nil {
		return fmt.Errorf("タスク %s の下書きが%w", name, err)
	}
	return nil
}

// Approve は承認画面で見せた版の下書きを登録し、自動の起動を設定し直す。
func (s *Service) Approve(ctx context.Context, name, version string) error {
	d, err := s.store.Approve(ctx, name, version)
	if errors.Is(err, store.ErrVersion) {
		return diag.List{{Path: "/version", Message: err.Error()}}
	}
	if err != nil {
		return fmt.Errorf("タスク %s の下書きが%w", name, err)
	}
	s.schedule(d, true)
	return nil
}

// RunSummary は実行の概要。
type RunSummary struct {
	ID   string `json:"id"`
	Task string `json:"task"`
	// Trial なら試しに動かした実行。
	Trial   bool            `json:"trial,omitempty"`
	State   store.State     `json:"state"`
	Error   json.RawMessage `json:"error,omitempty"`
	Created time.Time       `json:"createdAt"`
	Updated time.Time       `json:"updatedAt"`
}

func summary(r store.Run) RunSummary {
	return RunSummary{ID: r.ID, Task: r.Task, Trial: r.Trial, State: r.State, Error: r.Error, Created: r.Created, Updated: r.Updated}
}

// TaskSummary はタスクの一覧の 1 行。
type TaskSummary struct {
	Name string `json:"name"`
	// Approved なら承認済みの版がある。なければ承認を待つ新しいタスク。
	Approved bool            `json:"approved"`
	Trigger  json.RawMessage `json:"trigger,omitempty"`
	Enabled  bool            `json:"enabled"`
	// Next は次に日時で起動する日時。
	Next *time.Time  `json:"next,omitempty"`
	Last *RunSummary `json:"last,omitempty"`
	// Pending なら、承認を待つ下書き(新しいタスクか変更)がある。
	Pending bool `json:"pending"`
}

// TaskDetail はタスクと、その承認済みの版と、承認を待つ下書き。
type TaskDetail struct {
	TaskSummary
	Current *Revision `json:"current,omitempty"`
	Draft   *Revision `json:"draft,omitempty"`
}

// Tasks は承認済みと承認待ちのタスクを名前の順に返す。
func (s *Service) Tasks(ctx context.Context) ([]TaskSummary, error) {
	tasks, err := s.store.Documents(ctx, store.Tasks)
	if err != nil {
		return nil, err
	}
	drafts, err := s.store.Documents(ctx, store.Drafts)
	if err != nil {
		return nil, err
	}
	last, err := s.store.Runs(ctx, store.RunFilter{LatestPerTask: true})
	if err != nil {
		return nil, err
	}
	rows := map[string]*TaskSummary{}
	for _, d := range tasks {
		rows[d.Name] = s.summarize(d)
	}
	for _, d := range drafts {
		if rows[d.Name] == nil {
			rows[d.Name] = &TaskSummary{Name: d.Name}
		}
		rows[d.Name].Pending = true
	}
	for _, r := range last {
		if row := rows[r.Task]; row != nil {
			sum := summary(r)
			row.Last = &sum
		}
	}
	out := []TaskSummary{}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		out = append(out, *rows[name])
	}
	return out, nil
}

func (s *Service) summarize(d store.Document) *TaskSummary {
	row := &TaskSummary{Name: d.Name, Approved: true, Enabled: d.Enabled}
	rev, err := s.revision(d)
	if err != nil {
		s.log.Error("承認済みのタスクが読めません", "task", d.Name, "error", err)
		return row
	}
	row.Trigger = rev.Trigger
	if t, _ := s.load(d); d.Enabled && t.Trigger != nil {
		if next := t.Trigger.Next(time.Now()); !next.IsZero() {
			row.Next = &next
		}
	}
	return row
}

// Task はタスクを返す。
func (s *Service) Task(ctx context.Context, name string) (TaskDetail, error) {
	var out TaskDetail
	out.Name = name
	if d, err := s.store.Document(ctx, store.Tasks, name); err == nil {
		out.TaskSummary = *s.summarize(d)
		if out.Current, err = s.revision(d); err != nil {
			return out, err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if d, err := s.store.Document(ctx, store.Drafts, name); err == nil {
		out.Pending = true
		if out.Draft, err = s.revision(d); err != nil {
			return out, err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return out, err
	}
	if out.Current == nil && out.Draft == nil {
		return out, fmt.Errorf("タスク %s が%w", name, ErrNotFound)
	}
	last, err := s.store.Runs(ctx, store.RunFilter{Task: name, LatestPerTask: true})
	if err != nil {
		return out, err
	}
	if len(last) > 0 {
		sum := summary(last[0])
		out.Last = &sum
	}
	return out, nil
}

// DeleteTask はタスクとその下書きを消し、自動の起動を止める。動いている実行は続け、実行の記録は保持期間まで残す。
func (s *Service) DeleteTask(ctx context.Context, name string) error {
	errTask := s.store.DeleteDocument(ctx, store.Tasks, name)
	errDraft := s.store.DeleteDocument(ctx, store.Drafts, name)
	if errors.Is(errTask, ErrNotFound) && errors.Is(errDraft, ErrNotFound) {
		return fmt.Errorf("タスク %s が%w", name, ErrNotFound)
	}
	for _, err := range []error{errTask, errDraft} {
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	s.unschedule(name)
	return nil
}

// SetEnabled はタスクの自動の起動を有効か無効にする。
func (s *Service) SetEnabled(ctx context.Context, name string, enabled bool) error {
	if err := s.store.SetEnabled(ctx, name, enabled); err != nil {
		return fmt.Errorf("タスク %s が%w", name, err)
	}
	d, err := s.store.Document(ctx, store.Tasks, name)
	if err != nil {
		return err
	}
	s.schedule(d, true)
	return nil
}

// schedule は承認済みのタスクの自動の起動を設定し直す。
// reset なら、見張るフォルダに今あるファイルでは起動しない。そうでなければ、止まっている間に置かれたファイルでも起動する。
func (s *Service) schedule(d store.Document, reset bool) {
	s.unschedule(d.Name)
	t, err := s.load(d)
	if err != nil {
		s.log.Error("承認済みのタスクが読めません", "task", d.Name, "error", err)
		return
	}
	if !d.Enabled || t.Trigger == nil || t.Trigger.Watch == nil {
		if reset {
			if err := s.store.ResetWatchedFiles(s.ctx, d.Name, nil); err != nil {
				s.log.Error("見張るファイルの記録を消せません", "task", d.Name, "error", err)
			}
		}
	}
	if !d.Enabled || t.Trigger == nil {
		return
	}
	name := d.Name
	var stop func()
	switch {
	case t.Trigger.Watch != nil:
		w, err := s.newWatcher(name, t.Trigger, reset)
		if err != nil {
			s.log.Error("フォルダを見張れません", "task", name, "error", err)
			return
		}
		ctx, cancel := context.WithCancel(s.ctx)
		done := make(chan struct{})
		s.wg.Go(func() {
			defer close(done)
			w.run(ctx)
		})
		stop = func() { cancel(); <-done }
	case t.Trigger.Schedule != nil:
		args := t.Trigger.Args
		id := s.cron.Schedule(t.Trigger.Schedule, cron.FuncJob(func() {
			if s.paused.Load() {
				s.log.Info("一時停止中なので定期起動しません", "task", name)
				return
			}
			if _, err := s.Start(s.ctx, name, args); err != nil {
				s.log.Error("定期起動できません", "task", name, "error", err)
			}
		}))
		stop = func() { s.cron.Remove(id) }
	}
	s.mu.Lock()
	s.triggers[name] = stop
	s.mu.Unlock()
}

// unschedule はタスクの自動の起動を止める。止まるまで待つ。
func (s *Service) unschedule(name string) {
	s.mu.Lock()
	stop, ok := s.triggers[name]
	delete(s.triggers, name)
	s.mu.Unlock()
	// 見張りは止まるまでに実行を始めることがあり、それには s.mu が要るので、放してから待つ
	if ok {
		stop()
	}
}

const pausedFlag = "scheduler.paused"

// SchedulerPaused は、すべてのタスクの自動の起動を一時停止しているかを返す。
func (s *Service) SchedulerPaused() bool { return s.paused.Load() }

// SetSchedulerPaused は、すべてのタスクの自動の起動を一時停止するか再開する。動いている実行と手で動かす実行は止めない。
// 一時停止の間に見張るフォルダに置かれたファイルでは、再開したときに起動する。
func (s *Service) SetSchedulerPaused(ctx context.Context, paused bool) error {
	if err := s.store.SetFlag(ctx, pausedFlag, paused); err != nil {
		return err
	}
	s.paused.Store(paused)
	s.notify()
	return nil
}

// Start は承認済みのタスクを引数を渡して動かし始め、実行 ID を返す。params が nil なら自動の起動の引数を使う。
// 引数の誤りは本文の params の位置付きの diag.List で返す。
func (s *Service) Start(ctx context.Context, name string, params map[string]any) (string, error) {
	d, err := s.store.Document(ctx, store.Tasks, name)
	if err != nil {
		return "", fmt.Errorf("承認済みのタスク %s が%w", name, err)
	}
	return s.startRun(ctx, d, params, false)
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
	return s.startRun(ctx, d, params, true)
}

func (s *Service) startRun(ctx context.Context, d store.Document, params map[string]any, trial bool) (string, error) {
	r, err := s.newRun(d, params, trial)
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
func (s *Service) newRun(d store.Document, params map[string]any, trial bool) (store.Run, error) {
	t, err := s.load(d)
	if err != nil {
		return store.Run{}, err
	}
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
	return store.Run{ID: rand.Text(), Task: d.Name, Body: t.Raw, Params: rawParams, Trial: trial, State: store.Running}, nil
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
	s.mu.Lock()
	if _, ok := s.runs[r.ID]; ok {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	a := &active{cancel: cancel, done: make(chan struct{})}
	s.runs[r.ID] = a
	s.wg.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.wg.Done()
		defer close(a.done)
		defer cancel()
		output, pages, err := s.execute(ctx, r)
		s.mu.Lock()
		cancelled := a.cancelled
		delete(s.runs, r.ID)
		s.mu.Unlock()

		event := runner.Event{Type: "state"}
		var rawOutput, rawErr json.RawMessage
		var re RunError
		switch {
		case cancelled:
			event.State = string(store.Cancelled)
		case s.ctx.Err() != nil:
			// 終了するときは running のまま残し、次に開いたときに続ける
			return
		case err == nil:
			event.State = string(store.Done)
			if rawOutput, err = json.Marshal(output); err == nil {
				break
			}
			fallthrough
		default:
			re = runError(err)
			event.State, event.Path, event.Key, event.Error = string(store.Failed), re.Path, re.Key, re.Message
			rawErr, _ = json.Marshal(re)
		}
		// 終了の処理は実行の文脈が切れても最後まで行う
		bg := context.WithoutCancel(ctx)
		err = s.store.Transition(bg, r.ID, []store.State{store.Running}, store.State(event.State), rawOutput, rawErr)
		if err != nil {
			s.log.Error("実行の結果を保存できません", "run", r.ID, "error", err)
		}
		s.publish(bg, r.ID, event)
		s.log.Info("実行が終わりました", "run", r.ID, "task", r.Task, "state", event.State)
		// 試しに動かした実行は、承認の前に人がその場で結果を見るので調べない
		if err == nil && event.State == string(store.Failed) && !r.Trial {
			s.startInvestigation(bg, r, re, pages)
		}
		if err == nil && !resumable(store.State(event.State)) {
			if err := s.removeFiles(r.ID); err != nil {
				s.log.Warn("作業フォルダを消せません", "run", r.ID, "error", err)
			}
		}
	}()
}

// execute は実行を動かす。失敗したときは、調べる材料として開いていたもの(ブラウザのページなど)の様子も返す。
func (s *Service) execute(ctx context.Context, r store.Run) (any, map[string]string, error) {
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
		Sleep:    s.sleep,
	}
	output, err := run.Run(ctx, params)
	var pages map[string]string
	if err != nil && ctx.Err() == nil && s.needsEvidence(ctx, r, err) {
		pages = env.Inspect(ctx)
	}
	return output, pages, err
}

// Event は実行の経過。Seq はすべての実行を通した通し番号。
type Event struct {
	Seq  int64           `json:"seq"`
	Run  string          `json:"run"`
	Task string          `json:"task"`
	Body json.RawMessage `json:"event"`
}

// publish は実行の経過を保存し、購読している人に知らせる。
func (s *Service) publish(ctx context.Context, run string, event runner.Event) {
	if event.Time.IsZero() {
		event.Time = time.Now()
	}
	body, err := json.Marshal(event)
	if err != nil {
		s.log.Error("経過を JSON にできません", "run", run, "error", err)
		return
	}
	if _, err := s.store.AddEvent(ctx, run, body); err != nil {
		s.log.Error("経過を保存できません", "run", run, "error", err)
		return
	}
	s.notify()
}

func (s *Service) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subscribers {
		select {
		case ch <- struct{}{}:
		default:
			// まだ読まれていない知らせがあれば、それで足りる
		}
	}
}

// Subscribe は、新しい経過が保存されたことと、自動の起動の一時停止が切り替わったことを知らせる。
// 経過は Events で、一時停止は SchedulerPaused で読む。終わったら cancel を呼ぶ。
func (s *Service) Subscribe() (notify <-chan struct{}, cancel func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.subscribers, ch)
	}
}

// Events は通し番号が after より後の経過を古い順に返す。run が空ならすべての実行。
func (s *Service) Events(ctx context.Context, run string, after int64) ([]Event, error) {
	events, err := s.store.Events(ctx, run, after)
	if err != nil {
		return nil, err
	}
	out := make([]Event, len(events))
	for i, e := range events {
		out[i] = Event(e)
	}
	return out, nil
}

// LastEventSeq はいちばん新しい経過の通し番号。
func (s *Service) LastEventSeq(ctx context.Context) (int64, error) {
	return s.store.LastEventSeq(ctx)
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
	s.mu.Lock()
	a, ok := s.runs[id]
	if ok {
		a.cancelled = true
		a.cancel()
	}
	s.mu.Unlock()
	if !ok {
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

// secretOrigin は秘密情報の入力先を、保管庫と同じ形のオリジンにする。
func secretOrigin(raw string) (string, error) {
	o, err := origin.Of(raw)
	if err != nil {
		return "", diag.List{{Path: "/origin", Message: err.Error()}}
	}
	return o, nil
}

// SetSecret は秘密情報を、入力先のオリジンと名前で保管庫に置き、登録したことを覚える。
func (s *Service) SetSecret(ctx context.Context, rawOrigin, name, value string) error {
	o, err := secretOrigin(rawOrigin)
	if err != nil {
		return err
	}
	if err := s.secrets.Set(ctx, o, name, value); err != nil {
		return err
	}
	return s.store.AddSecretName(ctx, store.SecretName{Origin: o, Name: name})
}

// DeleteSecret は秘密情報を消し、登録したことを忘れる。
func (s *Service) DeleteSecret(ctx context.Context, rawOrigin, name string) error {
	o, err := secretOrigin(rawOrigin)
	if err != nil {
		return err
	}
	if err := s.secrets.Delete(ctx, o, name); err != nil {
		return err
	}
	return s.store.DeleteSecretName(ctx, store.SecretName{Origin: o, Name: name})
}

// Secrets は登録した秘密情報のオリジンと名前を返す。値は返さない。
func (s *Service) Secrets(ctx context.Context) ([]store.SecretName, error) {
	return s.store.SecretNames(ctx)
}

// Settings は設定を返す。
func (s *Service) Settings(ctx context.Context) (map[string]json.RawMessage, error) {
	return s.store.Settings(ctx)
}

// SettingsSchema は設定の JSON Schema。
func (s *Service) SettingsSchema() map[string]any { return s.catalog.SettingsSchema() }

// PutSettings は設定を検証して置き換える。誤りは diag.List で返す。
func (s *Service) PutSettings(ctx context.Context, settings map[string]json.RawMessage) error {
	if errs := s.catalog.CheckSettings(settings); len(errs) > 0 {
		return errs
	}
	return s.store.PutSettings(ctx, settings)
}

// Chat はコーディネーターとの会話の発言を古い順に返す。
func (s *Service) Chat(ctx context.Context) ([]json.RawMessage, error) { return s.store.Chat(ctx) }

// AddChat はコーディネーターとの会話に発言を順に足す。すべて足すか、何も足さない。
func (s *Service) AddChat(ctx context.Context, bodies ...json.RawMessage) error {
	return s.store.AddChat(ctx, bodies...)
}

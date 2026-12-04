// Package service は常駐して、シナリオの下書き・承認・起動と、実行の再開・記録を受け持つ。
// GUI・CLI・コーディネーターは、api パッケージの HTTP API を通してこれを使う。
package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/robfig/cron/v3"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

// ErrNotFound は指したものがないこと。
var ErrNotFound = store.ErrNotFound

// ErrConflict は今の状態ではできないこと。
var ErrConflict = errors.New("今の状態ではできません")

// Options はサービスの作り方。
type Options struct {
	// Dir はデータを置くフォルダ。andy.db、シナリオごとの作業フォルダ work/、実行ごとの状態 runs/ を置く。
	Dir      string
	Secrets  secrets.Store
	Families []op.Family
	Logger   *slog.Logger
}

// Service は常駐するサービス。
type Service struct {
	dir      string
	store    *store.Store
	secrets  secrets.Store
	catalog  op.Catalog
	settings map[string]*schema.Schema
	families []op.Family
	log      *slog.Logger
	cron     *cron.Cron

	ctx    context.Context
	stop   context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	runs   map[string]*active
	jobs   map[string]cron.EntryID
	topics map[string]map[chan store.Event]struct{}
}

type active struct {
	cancel    context.CancelFunc
	cancelled bool
	done      chan struct{}
}

// Open はサービスを作る。終わっていなかった実行を続きから動かし、承認済みのシナリオの定期起動を設定する。
func Open(opts Options) (*Service, error) {
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(opts.Dir, "andy.db"))
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, stop := context.WithCancel(context.Background())
	s := &Service{
		dir:      opts.Dir,
		store:    st,
		secrets:  opts.Secrets,
		catalog:  op.NewCatalog(opts.Families...),
		settings: map[string]*schema.Schema{},
		families: opts.Families,
		log:      logger,
		cron:     cron.New(cron.WithParser(scenario.CronParser)),
		ctx:      ctx,
		stop:     stop,
		runs:     map[string]*active{},
		jobs:     map[string]cron.EntryID{},
		topics:   map[string]map[chan store.Event]struct{}{},
	}
	for _, f := range opts.Families {
		if f.Section != "" {
			s.settings[f.Section] = schema.MustCompile(f.SettingsSchema)
		}
	}
	running, err := st.Runs(ctx, store.Running)
	if err != nil {
		st.Close()
		return nil, err
	}
	for _, r := range running {
		s.launch(r)
	}
	scenarios, err := st.Scenarios(ctx)
	if err != nil {
		s.Close()
		return nil, err
	}
	for _, d := range scenarios {
		if sc, err := scenario.Load(d.Body, s.catalog); err == nil {
			s.schedule(sc)
		} else {
			s.log.Error("承認済みのシナリオが読めません", "scenario", d.Name, "error", err)
		}
	}
	s.cron.Start()
	return s, nil
}

// Close は定期起動と実行を止める。実行は running のまま残り、次に開いたときに続きから動く。
func (s *Service) Close() error {
	<-s.cron.Stop().Done()
	s.stop()
	s.wg.Wait()
	return s.store.Close()
}

// Schema はシナリオを書くための JSON Schema。
func (s *Service) Schema() map[string]any { return scenario.Schema(s.catalog) }

// Draft は下書きの検証の結果。
type Draft struct {
	Name    string          `json:"name"`
	Version string          `json:"version"`
	Flows   []scenario.Flow `json:"flows"`
}

// PutDraft は下書きを検証して置く。通れば、承認画面に出すデータの流れと、承認に要る版を返す。
// 誤りは diag.List で返す。
func (s *Service) PutDraft(ctx context.Context, raw []byte) (Draft, error) {
	sc, err := scenario.Load(raw, s.catalog)
	if err != nil {
		return Draft{}, err
	}
	body, version, err := canonical(raw)
	if err != nil {
		return Draft{}, err
	}
	if err := s.store.PutDraft(ctx, store.Document{Name: sc.Name, Body: body, Version: version}); err != nil {
		return Draft{}, err
	}
	return Draft{Name: sc.Name, Version: version, Flows: scenario.Flows(sc)}, nil
}

// canonical は JSON を整えて、その版(ハッシュ)を返す。
func canonical(raw []byte) (json.RawMessage, string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, "", err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(body)
	return body, hex.EncodeToString(sum[:8]), nil
}

// Document はシナリオの JSON と、そのデータの流れ。
type Document struct {
	store.Document
	Flows []scenario.Flow `json:"flows"`
}

func (s *Service) withFlows(d store.Document) Document {
	out := Document{Document: d, Flows: []scenario.Flow{}}
	if sc, err := scenario.Load(d.Body, s.catalog); err == nil {
		out.Flows = scenario.Flows(sc)
	}
	return out
}

func (s *Service) Drafts(ctx context.Context) ([]store.Document, error) { return s.store.Drafts(ctx) }

func (s *Service) Draft(ctx context.Context, name string) (Document, error) {
	d, err := s.store.Draft(ctx, name)
	return s.withFlows(d), err
}

func (s *Service) DeleteDraft(ctx context.Context, name string) error {
	return s.store.DeleteDraft(ctx, name)
}

// Approve は承認画面で見せた版の下書きだけを登録し、定期起動を設定し直す。
func (s *Service) Approve(ctx context.Context, name, version string) error {
	d, err := s.store.Approve(ctx, name, version)
	if errors.Is(err, store.ErrVersion) {
		return diag.List{{Path: "/version", Message: err.Error()}}
	}
	if err != nil {
		return err
	}
	sc, err := scenario.Load(d.Body, s.catalog)
	if err != nil {
		return err
	}
	s.schedule(sc)
	return nil
}

func (s *Service) Scenarios(ctx context.Context) ([]store.Document, error) {
	return s.store.Scenarios(ctx)
}

func (s *Service) Scenario(ctx context.Context, name string) (Document, error) {
	d, err := s.store.Scenario(ctx, name)
	return s.withFlows(d), err
}

// DeleteScenario は承認済みのシナリオを消し、定期起動を止める。動いている実行は止めない。
func (s *Service) DeleteScenario(ctx context.Context, name string) error {
	if err := s.store.DeleteScenario(ctx, name); err != nil {
		return err
	}
	s.unschedule(name)
	return nil
}

func (s *Service) schedule(sc *scenario.Scenario) {
	s.unschedule(sc.Name)
	if sc.Schedule == "" {
		return
	}
	name := sc.Name
	id, err := s.cron.AddFunc(sc.Schedule, func() {
		if _, err := s.Start(s.ctx, name, map[string]any{}); err != nil {
			s.log.Error("定期起動できません", "scenario", name, "error", err)
		}
	})
	if err != nil {
		s.log.Error("定期起動を設定できません", "scenario", name, "error", err)
		return
	}
	s.mu.Lock()
	s.jobs[name] = id
	s.mu.Unlock()
}

func (s *Service) unschedule(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.jobs[name]; ok {
		s.cron.Remove(id)
		delete(s.jobs, name)
	}
}

// Start は承認済みのシナリオを引数を渡して動かし始め、実行 ID を返す。引数の誤りは diag.List で返す。
func (s *Service) Start(ctx context.Context, name string, params map[string]any) (string, error) {
	d, err := s.store.Scenario(ctx, name)
	if err != nil {
		return "", err
	}
	sc, err := scenario.Load(d.Body, s.catalog)
	if err != nil {
		return "", err
	}
	if params == nil {
		params = map[string]any{}
	}
	if errs := scenario.CheckParams(sc, params); len(errs) > 0 {
		return "", errs
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	r := store.Run{ID: rand.Text(), Scenario: name, Body: d.Body, Params: rawParams, State: store.Running}
	if err := s.store.CreateRun(ctx, r); err != nil {
		return "", err
	}
	s.launch(r)
	return r.ID, nil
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
		output, err := s.execute(ctx, r)
		s.mu.Lock()
		cancelled := a.cancelled
		delete(s.runs, r.ID)
		s.mu.Unlock()

		state, rawOutput, rawErr := store.Done, json.RawMessage(nil), json.RawMessage(nil)
		switch {
		case cancelled:
			state = store.Cancelled
		case s.ctx.Err() != nil:
			// 終了するときは running のまま残し、次に開いたときに続ける
			return
		case err != nil:
			state = store.Failed
			rawErr, _ = json.Marshal(runError(err))
		default:
			if rawOutput, err = json.Marshal(output); err != nil {
				state, rawOutput = store.Failed, nil
				rawErr, _ = json.Marshal(RunError{Message: err.Error()})
			}
		}
		// 終了の処理は実行の文脈が切れても最後まで行う
		bg := context.WithoutCancel(ctx)
		if err := s.store.FinishRun(bg, r.ID, state, rawOutput, rawErr); err != nil {
			s.log.Error("実行の結果を保存できません", "run", r.ID, "error", err)
		}
		s.publish(bg, r.ID, map[string]any{"type": "state", "state": state, "error": rawErr})
		s.log.Info("実行が終わりました", "run", r.ID, "scenario", r.Scenario, "state", state)
	}()
}

func (s *Service) execute(ctx context.Context, r store.Run) (any, error) {
	sc, err := scenario.Load(r.Body, s.catalog)
	if err != nil {
		return nil, err
	}
	var params map[string]any
	if err := json.Unmarshal(r.Params, &params); err != nil {
		return nil, err
	}
	workdir := filepath.Join(s.dir, "work", sc.Name)
	stateDir := filepath.Join(s.dir, "runs", r.ID)
	for _, d := range []string{workdir, stateDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	env := &op.Env{RunID: r.ID, Workdir: root, Origins: sc.Origins, Secrets: s.secrets, Settings: settings, StateDir: stateDir}
	defer func() {
		if err := env.Close(); err != nil {
			s.log.Warn("操作の後片付けに失敗しました", "run", r.ID, "error", err)
		}
	}()
	run := &runner.Runner{
		Scenario: sc,
		Journal:  s.store.Journal(r.ID),
		Env:      env,
		Event:    func(e runner.Event) { s.publish(context.WithoutCancel(ctx), r.ID, e) },
	}
	return run.Run(ctx, params)
}

// publish は実行の経過を保存し、購読している人に送る。
func (s *Service) publish(ctx context.Context, run string, event any) {
	body, err := json.Marshal(event)
	if err != nil {
		s.log.Error("経過を JSON にできません", "run", run, "error", err)
		return
	}
	seq, err := s.store.AddEvent(ctx, run, body)
	if err != nil {
		s.log.Error("経過を保存できません", "run", run, "error", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.topics[run] {
		select {
		case ch <- store.Event{Seq: seq, Body: body}:
		default:
			// 受け取りが追いつかない購読者は、取りこぼしを Events で取り直す
		}
	}
}

// Subscribe は実行の新しい経過を受け取る。終わったら cancel を呼ぶ。
func (s *Service) Subscribe(run string) (events <-chan store.Event, cancel func()) {
	ch := make(chan store.Event, 64)
	s.mu.Lock()
	if s.topics[run] == nil {
		s.topics[run] = map[chan store.Event]struct{}{}
	}
	s.topics[run][ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.topics[run], ch)
		if len(s.topics[run]) == 0 {
			delete(s.topics, run)
		}
	}
}

// Events は実行の経過のうち、通し番号が after より後のもの。
func (s *Service) Events(ctx context.Context, run string, after int64) ([]store.Event, error) {
	return s.store.Events(ctx, run, after)
}

// Runs はすべての実行を新しい順に返す。
func (s *Service) Runs(ctx context.Context) ([]store.Run, error) { return s.store.Runs(ctx, "") }

// RunDetail は実行と、始めたときのシナリオの写しと、記録。
type RunDetail struct {
	store.Run
	Definition json.RawMessage            `json:"definition"`
	Journal    map[string]json.RawMessage `json:"journal"`
}

// Run は実行を返す。
func (s *Service) Run(ctx context.Context, id string) (RunDetail, error) {
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return RunDetail{}, err
	}
	journal, err := s.store.Journal(id).Entries(ctx)
	if err != nil {
		return RunDetail{}, err
	}
	return RunDetail{Run: r, Definition: r.Body, Journal: journal}, nil
}

// Resume は失敗した実行を記録から続ける。
func (s *Service) Resume(ctx context.Context, id string) error {
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return err
	}
	if r.State != store.Failed && r.State != store.Cancelled {
		return fmt.Errorf("実行 %s は %s です: %w", id, r.State, ErrConflict)
	}
	if err := s.store.FinishRun(ctx, id, store.Running, nil, nil); err != nil {
		return err
	}
	s.publish(ctx, id, map[string]any{"type": "state", "state": store.Running})
	s.launch(r)
	return nil
}

// Cancel は動いている実行を止める。止めた実行は Resume で続けられる。
func (s *Service) Cancel(ctx context.Context, id string) error {
	if _, err := s.store.Run(ctx, id); err != nil {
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
// done なら動いたとして出力を null で記録し、そうでなければ次に動かし直す。
func (s *Service) ResolveEffect(ctx context.Context, id, key string, done bool) error {
	r, err := s.store.Run(ctx, id)
	if err != nil {
		return err
	}
	if r.State == store.Running {
		return fmt.Errorf("実行 %s は動いています: %w", id, ErrConflict)
	}
	j := s.store.Journal(id)
	started, ok, err := j.Get(key + runner.StartedSuffix)
	if err != nil {
		return err
	}
	if !ok || string(started) != "true" {
		return diag.List{{Path: "/key", Message: "動いたか分からない操作の記録ではありません: " + key}}
	}
	if done {
		return j.Put(key, json.RawMessage("null"))
	}
	return j.Put(key+runner.StartedSuffix, json.RawMessage("false"))
}

// SetSecret は秘密情報を、入力先のオリジンと名前で保管庫に置く。
func (s *Service) SetSecret(ctx context.Context, origin, name, value string) error {
	if _, err := secrets.Origin(origin); err != nil {
		return diag.List{{Path: "/origin", Message: err.Error()}}
	}
	return s.secrets.Set(ctx, origin, name, value)
}

// DeleteSecret は秘密情報を消す。
func (s *Service) DeleteSecret(ctx context.Context, origin, name string) error {
	return s.secrets.Delete(ctx, origin, name)
}

// Settings は設定を返す。
func (s *Service) Settings(ctx context.Context) (map[string]json.RawMessage, error) {
	return s.store.Settings(ctx)
}

// SettingsSchema は設定の JSON Schema。
func (s *Service) SettingsSchema() map[string]any {
	props := map[string]any{}
	for name := range s.settings {
		props[name] = map[string]any{"$ref": "#/$defs/" + name}
	}
	defs := map[string]any{}
	for _, f := range s.families {
		if f.Section != "" {
			defs[f.Section] = f.SettingsSchema
		}
	}
	return map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
		"$defs":                defs,
	}
}

// PutSettings は設定を検証して置き換える。誤りは diag.List で返す。
func (s *Service) PutSettings(ctx context.Context, settings map[string]json.RawMessage) error {
	var errs diag.List
	for _, name := range sortedKeys(settings) {
		sch, ok := s.settings[name]
		path := diag.Pointer("", name)
		if !ok {
			errs.Add(path, "知らない設定です")
			continue
		}
		var v any
		if err := json.Unmarshal(settings[name], &v); err != nil {
			errs.Add(path, "JSON として読めません: %v", err)
			continue
		}
		errs = append(errs, sch.Validate(v, path)...)
	}
	if len(errs) > 0 {
		return errs
	}
	return s.store.PutSettings(ctx, settings)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

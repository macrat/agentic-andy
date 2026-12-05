package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// maxLoaded は読んだタスクを覚えておく数の上限。超えたら忘れて読み直す。
const maxLoaded = 256

// taskCache は読んだタスク。キーは版。
type taskCache struct {
	mu     sync.Mutex
	loaded map[string]*scenario.Task
}

// load はタスクの JSON を読む。同じ版は読み直さない。
func (s *Service) load(d store.Document) (*scenario.Task, error) {
	c := &s.tasks
	c.mu.Lock()
	t, ok := c.loaded[d.Version]
	c.mu.Unlock()
	if ok {
		return t, nil
	}
	t, err := scenario.LoadTask(d.Body, s.catalog)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.loaded == nil || len(c.loaded) >= maxLoaded {
		c.loaded = map[string]*scenario.Task{}
	}
	c.loaded[d.Version] = t
	return t, nil
}

// Revision はタスクの 1 つの版。
type Revision struct {
	Version  string          `json:"version"`
	Scenario json.RawMessage `json:"scenario"`
	Trigger  json.RawMessage `json:"trigger,omitempty"`
	Flows    []scenario.Flow `json:"flows"`
	// Trial は、この版をいちばん新しく試しに動かした実行。
	Trial *RunSummary `json:"trial,omitempty"`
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
	s.notice(Notice{Kind: NoticeApproval, Task: name})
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
	for _, rev := range []*Revision{out.Current, out.Draft} {
		if rev == nil {
			continue
		}
		trials, err := s.store.Runs(ctx, store.RunFilter{Task: name, Version: rev.Version, Kind: store.Trial, Limit: 1})
		if err != nil {
			return out, err
		}
		if len(trials) > 0 {
			sum := summary(trials[0])
			rev.Trial = &sum
		}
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

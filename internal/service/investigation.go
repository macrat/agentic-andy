package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// maxInvestigations は同時に動かす調査の数の上限。多くの実行が一度に失敗しても LLM に一度に頼みすぎない。
const maxInvestigations = 2

// investigations は失敗した実行の調査の仕方。
type investigations struct {
	// run は失敗した実行を調べる。nil なら調べない。
	run func(ctx context.Context, in investigate.Input) (investigate.Report, error)
	// announce は終わった調査を会話の発言にする。nil なら会話に足さない。
	announce func(v Investigation) (json.RawMessage, error)
	// slots は動いている調査の数を maxInvestigations までに抑える。
	slots chan struct{}
}

func newInvestigations(run func(context.Context, investigate.Input) (investigate.Report, error), announce func(Investigation) (json.RawMessage, error)) investigations {
	return investigations{run: run, announce: announce, slots: make(chan struct{}, maxInvestigations)}
}

func (i *investigations) enabled() bool { return i.run != nil }

// Investigation は失敗した実行の調査。State が done のときは、調べた結果(investigate.Report)がある。
type Investigation struct {
	Run   string                   `json:"run"`
	Task  string                   `json:"task"`
	State store.InvestigationState `json:"state"`
	investigate.Report
	// Error は調査そのものが失敗した理由。
	Error string `json:"error,omitempty"`
	// RepeatOf は、同じ失敗を前に調べた実行。結果はそのときのもの。
	RepeatOf string    `json:"repeatOf,omitempty"`
	Created  time.Time `json:"createdAt"`
	Updated  time.Time `json:"updatedAt"`
}

func investigation(v store.Investigation) (Investigation, error) {
	out := Investigation{Run: v.Run, Task: v.Task, State: v.State, Error: v.Error, RepeatOf: v.RepeatOf, Created: v.Created, Updated: v.Updated}
	if v.Report != nil {
		if err := json.Unmarshal(v.Report, &out.Report); err != nil {
			return out, err
		}
	}
	return out, nil
}

// Investigation は実行の調査を返す。
func (s *Service) Investigation(ctx context.Context, run string) (Investigation, error) {
	v, err := s.store.Investigation(ctx, run)
	if err != nil {
		return Investigation{}, fmt.Errorf("実行 %s の調査が%w", run, err)
	}
	return investigation(v)
}

// Reinvestigate は、終わった調査を、失敗したときに集めた材料で調べ直す。
func (s *Service) Reinvestigate(ctx context.Context, run string) error {
	if !s.investigations.enabled() {
		return fmt.Errorf("調査を使えません: %w", ErrConflict)
	}
	err := s.store.RetryInvestigation(ctx, run)
	if errors.Is(err, store.ErrState) {
		return fmt.Errorf("実行 %s は調べている最中です: %w", run, ErrConflict)
	}
	if err != nil {
		return fmt.Errorf("実行 %s の調査が%w", run, err)
	}
	s.investigate(run)
	return nil
}

// ApplyFix は、調査が出した直したタスクを、そのタスクの下書きとして置き、タスクの名前と下書きを返す。登録には承認が要る。
func (s *Service) ApplyFix(ctx context.Context, run string) (string, *Revision, error) {
	v, err := s.Investigation(ctx, run)
	if err != nil {
		return "", nil, err
	}
	if v.Proposal == nil {
		return "", nil, fmt.Errorf("実行 %s の調査は直したタスクを出していません: %w", run, ErrConflict)
	}
	rev, err := s.PutDraft(ctx, v.Task, v.Proposal)
	return v.Task, rev, err
}

// investigationKey は同じ失敗を見分けるキー。同じタスクの同じシナリオが、同じところで同じように失敗したら同じになる。
func investigationKey(r store.Run, re RunError) (string, error) {
	return runner.Digest([]any{r.Task, string(r.Body), re.Path, re.Message})
}

// needsEvidence は、失敗を調べるために材料を集める要るかを返す。同じ失敗を調べ終えていれば、その結果を使うので要らない。
func (s *Service) needsEvidence(ctx context.Context, r store.Run, err error) bool {
	if !s.investigations.enabled() {
		return false
	}
	key, keyErr := investigationKey(r, runError(err))
	if keyErr != nil {
		return true
	}
	done, dbErr := s.store.HasDoneInvestigation(ctx, key)
	return dbErr != nil || !done
}

// startInvestigation は失敗した実行の調査を置いて動かす。同じ失敗を調べ終えていれば、調べ直さずにその結果で知らせる。
func (s *Service) startInvestigation(ctx context.Context, r store.Run, re RunError, pages map[string]string) {
	if !s.investigations.enabled() {
		return
	}
	err := func() error {
		key, err := investigationKey(r, re)
		if err != nil {
			return err
		}
		evidence, err := json.Marshal(pages)
		if err != nil {
			return err
		}
		repeated, err := s.store.StartInvestigation(ctx, store.Investigation{Run: r.ID, Key: key, Evidence: evidence}, s.announcement())
		if err != nil {
			return err
		}
		if repeated {
			s.publish(ctx, r.ID, runner.Event{Type: "investigation", State: string(store.InvestigationDone)})
		} else {
			s.investigate(r.ID)
		}
		return nil
	}()
	if err != nil {
		s.log.Error("調査を始められません", "run", r.ID, "error", err)
	}
}

// announcement は、終わった調査を Options.Announce で会話の発言にする関数。Announce がなければ nil。
func (s *Service) announcement() store.Announce {
	announce := s.investigations.announce
	if announce == nil {
		return nil
	}
	return func(v store.Investigation) (json.RawMessage, error) {
		out, err := investigation(v)
		if err != nil {
			return nil, err
		}
		return announce(out)
	}
}

// investigate は pending の調査を裏で動かし、終えたら知らせる。
// サービスを閉じて止まった調査は pending のまま残し、次に開いたときに調べ直す。
func (s *Service) investigate(run string) {
	s.wg.Go(func() {
		select {
		case s.investigations.slots <- struct{}{}:
			defer func() { <-s.investigations.slots }()
		case <-s.ctx.Done():
			return
		}
		report, err := s.runInvestigation(s.ctx, run)
		if s.ctx.Err() != nil {
			return
		}
		var raw json.RawMessage
		reason := ""
		if err == nil {
			raw, err = json.Marshal(report)
		}
		if err != nil {
			raw, reason = nil, err.Error()
			s.log.Warn("調査が失敗しました", "run", run, "error", err)
		}
		bg := context.WithoutCancel(s.ctx)
		if err := s.store.FinishInvestigation(bg, run, raw, reason, s.announcement()); err != nil {
			s.log.Error("調査の結果を保存できません", "run", run, "error", err)
			return
		}
		state := store.InvestigationDone
		if raw == nil {
			state = store.InvestigationFailed
		}
		s.publish(bg, run, runner.Event{Type: "investigation", State: string(state)})
	})
}

func (s *Service) runInvestigation(ctx context.Context, run string) (investigate.Report, error) {
	var report investigate.Report
	v, err := s.store.Investigation(ctx, run)
	if err != nil {
		return report, err
	}
	var pages map[string]string
	if err := json.Unmarshal(v.Evidence, &pages); err != nil {
		return report, err
	}
	r, err := s.Run(ctx, run)
	if err != nil {
		return report, err
	}
	stored, err := s.store.Events(ctx, run, 0)
	if err != nil {
		return report, err
	}
	events := make([]json.RawMessage, len(stored))
	for i, e := range stored {
		events[i] = e.Body
	}
	var current json.RawMessage
	if d, err := s.store.Document(ctx, store.Tasks, r.Task); err == nil {
		current = d.Body
	} else if !errors.Is(err, ErrNotFound) {
		return report, err
	}
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return report, err
	}
	var files fs.FS
	if root, err := os.OpenRoot(s.workdir(run)); err == nil {
		defer root.Close()
		files = root.FS()
	}
	check := func(task []byte) error {
		_, err := scenario.LoadTask(task, s.catalog)
		return err
	}
	report, err = s.investigations.run(ctx, investigate.Input{
		Task: r.Task, Scenario: r.Scenario, Params: r.Params, Error: r.Error,
		Journal: r.Journal, Events: events, Pages: pages, Files: files,
		Current: current, Schema: s.schema, Check: check, Settings: settings,
	})
	if err != nil {
		return report, err
	}
	// 調査が確かめていても、保存する前に、今のタスクと操作の定義で確かめ直す。
	if err := report.Validate(current, check); err != nil {
		return report, fmt.Errorf("調査の結果が正しくありません: %w", err)
	}
	return report, nil
}

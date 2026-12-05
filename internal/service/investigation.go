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

// Investigation は失敗した実行の調査。
type Investigation struct {
	Run   string                   `json:"run"`
	Task  string                   `json:"task"`
	State store.InvestigationState `json:"state"`
	// Cause・Fix・Action・Proposal は、State が done のときの結果。
	Cause  string             `json:"cause,omitempty"`
	Fix    string             `json:"fix,omitempty"`
	Action investigate.Action `json:"action,omitempty"`
	// Proposal は直したタスク({trigger?, scenario})。ApplyFix で下書きにする。
	Proposal json.RawMessage `json:"proposal,omitempty"`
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
		var r investigate.Report
		if err := json.Unmarshal(v.Report, &r); err != nil {
			return out, err
		}
		out.Cause, out.Fix, out.Action, out.Proposal = r.Cause, r.Fix, r.Action, r.Proposal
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
	if s.investigator == nil {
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

// ApplyFix は、調査が出した直したタスクを、そのタスクの下書きとして置く。登録には承認が要る。
func (s *Service) ApplyFix(ctx context.Context, run string) (*Revision, error) {
	v, err := s.Investigation(ctx, run)
	if err != nil {
		return nil, err
	}
	if v.Proposal == nil {
		return nil, fmt.Errorf("実行 %s の調査は直したタスクを出していません: %w", run, ErrConflict)
	}
	return s.PutDraft(ctx, v.Task, v.Proposal)
}

// startInvestigation は失敗した実行の調査を置いて動かす。同じタスクの同じシナリオが同じところで同じように
// 失敗したことがあれば、調べ直さずにそのときの結果を使う。
func (s *Service) startInvestigation(ctx context.Context, r store.Run, re RunError, pages map[string]string) {
	if s.investigator == nil {
		return
	}
	key, err := runner.Digest([]any{r.Task, string(r.Body), re.Path, re.Message})
	if err != nil {
		s.log.Error("調査を始められません", "run", r.ID, "error", err)
		return
	}
	evidence, err := json.Marshal(evidence{Pages: pages})
	if err != nil {
		s.log.Error("調査を始められません", "run", r.ID, "error", err)
		return
	}
	repeat, err := s.store.StartInvestigation(ctx, store.Investigation{Run: r.ID, Task: r.Task, Key: key, Evidence: evidence})
	if err != nil {
		s.log.Error("調査を始められません", "run", r.ID, "error", err)
		return
	}
	if repeat != nil {
		s.notify(ctx, r.ID)
		return
	}
	s.investigate(r.ID)
}

// evidence は失敗したときに集めて保存する材料。
type evidence struct {
	Pages map[string]string `json:"pages,omitempty"`
}

// investigate は pending の調査を裏で動かす。終えたら OnInvestigated で知らせる。
// サービスを閉じて止まった調査は pending のまま残し、次に開いたときに調べ直す。
func (s *Service) investigate(run string) {
	s.wg.Go(func() {
		select {
		case s.investigations <- struct{}{}:
			defer func() { <-s.investigations }()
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
		if err := s.store.FinishInvestigation(bg, run, raw, reason); err != nil {
			s.log.Error("調査の結果を保存できません", "run", run, "error", err)
			return
		}
		s.notify(bg, run)
	})
}

func (s *Service) runInvestigation(ctx context.Context, run string) (investigate.Report, error) {
	var report investigate.Report
	v, err := s.store.Investigation(ctx, run)
	if err != nil {
		return report, err
	}
	var ev evidence
	if err := json.Unmarshal(v.Evidence, &ev); err != nil {
		return report, err
	}
	r, err := s.store.Run(ctx, run)
	if err != nil {
		return report, err
	}
	journal, err := s.store.OpenJournal(ctx, run)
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
	report, err = s.investigator(ctx, investigate.Input{
		Task: r.Task, Run: run, Scenario: r.Body, Params: r.Params, Error: r.Error,
		Journal: journal.Entries(), Events: events, Pages: ev.Pages, Files: files,
		Current: current, Schema: s.schema, Check: check, Settings: settings,
	})
	if err != nil {
		return report, err
	}
	// 調査が確かめていても、出したものは保存する前に確かめ直す。
	switch {
	case report.Action == investigate.Edit && report.Proposal == nil:
		return report, errors.New("調査が直したタスクを出しませんでした")
	case report.Action != investigate.Edit && report.Proposal != nil:
		report.Proposal = nil
	case report.Proposal != nil && current == nil:
		return report, errors.New("タスクが消されたので、直したタスクは出せません")
	case report.Proposal != nil:
		if err := check(report.Proposal); err != nil {
			return report, fmt.Errorf("調査が出した直したタスクが正しくありません: %w", err)
		}
	}
	return report, nil
}

// notify は終わった調査を OnInvestigated で知らせる。
func (s *Service) notify(ctx context.Context, run string) {
	if s.onInvestigated == nil {
		return
	}
	v, err := s.Investigation(ctx, run)
	if err != nil {
		s.log.Error("調査の結果を読めません", "run", run, "error", err)
		return
	}
	s.onInvestigated(ctx, v)
}

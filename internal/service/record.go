package service

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/store"
)

// record は 1 回の実行の記録(runner.Journal)と経過の置き先。
type record interface {
	runner.Journal
	// event は経過を知らせる。
	event(ctx context.Context, e runner.Event)
	// waitUntil は、待つステップで待ち終わる日時を置く。ゼロなら待っていない。
	waitUntil(ctx context.Context, until time.Time)
}

// storedRecord は、保存した実行の記録と経過。経過は保存して購読している人に知らせる。
type storedRecord struct {
	*store.Journal
	s  *Service
	id string
}

func (s *Service) openRecord(ctx context.Context, id string) (*storedRecord, error) {
	j, err := s.store.OpenJournal(ctx, id)
	if err != nil {
		return nil, err
	}
	return &storedRecord{Journal: j, s: s, id: id}, nil
}

func (r *storedRecord) event(ctx context.Context, e runner.Event) { r.s.publish(ctx, r.id, e) }

func (r *storedRecord) waitUntil(ctx context.Context, until time.Time) {
	if err := r.s.store.SetWaitUntil(ctx, r.id, until); err != nil {
		r.s.log.Error("待ち終わる日時を保存できません", "run", r.id, "error", err)
		return
	}
	e := runner.Event{Type: "wait"}
	if !until.IsZero() {
		e.Until = &until
	}
	r.s.publish(ctx, r.id, e)
}

// memoryRecord は、保存しない実行(Probe)の記録。経過はどこにも知らせない。
type memoryRecord struct {
	mu      sync.Mutex
	entries map[string]json.RawMessage
}

func (r *memoryRecord) Get(key string) (json.RawMessage, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.entries[key]
	return v, ok, nil
}

func (r *memoryRecord) Put(key string, value json.RawMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = map[string]json.RawMessage{}
	}
	r.entries[key] = value
	return nil
}

func (*memoryRecord) event(context.Context, runner.Event)  {}
func (*memoryRecord) waitUntil(context.Context, time.Time) {}

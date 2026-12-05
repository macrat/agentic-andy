package service

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/runner"
)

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
	s.events.notify()
}

// hub は、経過が保存されたことなどを購読している人に知らせる。
type hub struct {
	mu          sync.Mutex
	subscribers map[chan struct{}]struct{}
}

// notify は購読しているすべての人に知らせる。待たない。
func (h *hub) notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subscribers {
		select {
		case ch <- struct{}{}:
		default:
			// まだ読まれていない知らせがあれば、それで足りる
		}
	}
}

func (h *hub) subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subscribers == nil {
		h.subscribers = map[chan struct{}]struct{}{}
	}
	h.subscribers[ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subscribers, ch)
	}
}

// Subscribe は、新しい経過が保存されたことと、自動の起動の一時停止が切り替わったことを知らせる。
// 経過は Events で、一時停止は SchedulerPaused で読む。終わったら cancel を呼ぶ。
func (s *Service) Subscribe() (notify <-chan struct{}, cancel func()) { return s.events.subscribe() }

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

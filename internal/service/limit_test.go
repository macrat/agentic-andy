package service

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

// gauge は同時に動いている操作の数と、その最大を数える。
type gauge struct {
	now, peak atomic.Int32
}

func (g *gauge) enter() {
	n := g.now.Add(1)
	for {
		p := g.peak.Load()
		if n <= p || g.peak.CompareAndSwap(p, n) {
			return
		}
	}
}

func (g *gauge) leave() { g.now.Add(-1) }

// limited は同時に動かす実行の数の上限が max のサービスを開く。
func limited(t *testing.T, max int, sleep func(context.Context, time.Time) error, specs ...*op.Spec) *Service {
	t.Helper()
	s, err := Open(Options{Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: &secrets.Memory{}, Families: []op.Family{{Specs: specs}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), MaxRuns: max, Sleep: sleep})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// approve はタスクを下書きに置いて承認する。
func approve(t *testing.T, s *Service, name, task string) {
	t.Helper()
	ctx := context.Background()
	rev, err := s.PutDraft(ctx, name, []byte(task))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, name, rev.Version); err != nil {
		t.Fatal(err)
	}
}

// start はタスクを動かし始める。
func start(t *testing.T, s *Service, name string) string {
	t.Helper()
	id, err := s.Start(context.Background(), name, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// waitState は実行が state になるまで待つ。
func waitState(t *testing.T, s *Service, id string, state store.State) RunDetail {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := s.Run(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.State == state {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("実行 %s は %s のまま(%s を待っていた)", id, r.State, state)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// 上限より多く動かすと、上限を超えた分は前の実行が終わるまで待ち、待った分も最後には終わる。
func TestMaxRunsLimitsConcurrentRuns(t *testing.T) {
	t.Parallel()
	var g gauge
	release := make(chan struct{})
	s := limited(t, 2, nil, &op.Spec{Name: "t.block", Run: func(ctx context.Context, c *op.Call) (any, error) {
		g.enter()
		defer g.leave()
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}})
	approve(t, s, "a", `{"scenario":{"steps":[{"id":"x","op":"t.block"}]}}`)
	var ids []string
	for range 5 {
		ids = append(ids, start(t, s, "a"))
	}
	deadline := time.Now().Add(5 * time.Second)
	for g.now.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("動き出した実行 = %d", g.now.Load())
		}
		time.Sleep(time.Millisecond)
	}
	// 上限まで動いたあとも、ほかの実行は動き出さない
	time.Sleep(50 * time.Millisecond)
	if n := g.now.Load(); n != 2 {
		t.Errorf("同時に動いた実行 = %d, 上限 = 2", n)
	}
	for _, id := range ids {
		if r, _ := s.Run(context.Background(), id); r.State != store.Running {
			t.Errorf("待っている実行 %s の状態 = %s", id, r.State)
		}
	}
	close(release)
	for _, id := range ids {
		waitState(t, s, id, store.Done)
	}
	if p := g.peak.Load(); p != 2 {
		t.Errorf("同時に動いた実行の最大 = %d, 上限 = 2", p)
	}
}

// 待つステップで待っている実行は数えず、その間にほかの実行が動く。待ち終えたら順番を待って続きを動かす。
func TestWaitingRunYieldsSlot(t *testing.T) {
	t.Parallel()
	wake := make(chan struct{})
	sleeping := make(chan struct{}, 1)
	s := limited(t, 1, func(ctx context.Context, until time.Time) error {
		sleeping <- struct{}{}
		select {
		case <-wake:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, &op.Spec{Name: "t.value", Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
		return c.Args["value"], nil
	}})
	approve(t, s, "slow", `{"scenario":{"steps":[{"id":"w","wait":"P3D"},{"id":"x","op":"t.value","args":{"value":"slow"}}],"output":{"$ref":"x"}}}`)
	approve(t, s, "quick", `{"scenario":{"steps":[{"id":"x","op":"t.value","args":{"value":"quick"}}],"output":{"$ref":"x"}}}`)
	slow := start(t, s, "slow")
	<-sleeping
	quick := start(t, s, "quick")
	if r := waitState(t, s, quick, store.Done); string(r.Output) != `"quick"` {
		t.Errorf("quick の出力 = %s", r.Output)
	}
	if r, _ := s.Run(context.Background(), slow); r.State != store.Running {
		t.Errorf("待っている実行の状態 = %s", r.State)
	}
	close(wake)
	if r := waitState(t, s, slow, store.Done); string(r.Output) != `"slow"` {
		t.Errorf("slow の出力 = %s", r.Output)
	}
}

// 多くの実行を一度に始めても、上限を超えずにすべて終わる。
func TestManyConcurrentRuns(t *testing.T) {
	t.Parallel()
	var g gauge
	var calls atomic.Int32
	s := limited(t, 4, nil, &op.Spec{Name: "t.work", Run: func(ctx context.Context, c *op.Call) (any, error) {
		g.enter()
		defer g.leave()
		calls.Add(1)
		time.Sleep(time.Millisecond)
		return nil, nil
	}})
	approve(t, s, "a", `{"scenario":{"steps":[{"id":"x","op":"t.work"},{"id":"y","op":"t.work"}]}}`)
	const n = 200
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { ids[i] = start(t, s, "a") })
	}
	wg.Wait()
	for _, id := range ids {
		waitState(t, s, id, store.Done)
	}
	if p := g.peak.Load(); p > 4 {
		t.Errorf("同時に動いた実行の最大 = %d, 上限 = 4", p)
	}
	if c := calls.Load(); c != 2*n {
		t.Errorf("操作を呼んだ数 = %d, want %d", c, 2*n)
	}
}

// 順番を待っている実行を止めると、動かさずに止まる。
func TestCancelQueuedRun(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var calls atomic.Int32
	s := limited(t, 1, nil, &op.Spec{Name: "t.block", Run: func(ctx context.Context, c *op.Call) (any, error) {
		calls.Add(1)
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}})
	approve(t, s, "a", `{"scenario":{"steps":[{"id":"x","op":"t.block"}]}}`)
	first := start(t, s, "a")
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	queued := start(t, s, "a")
	if err := s.Cancel(context.Background(), queued); err != nil {
		t.Fatal(err)
	}
	waitState(t, s, queued, store.Cancelled)
	close(release)
	waitState(t, s, first, store.Done)
	if c := calls.Load(); c != 1 {
		t.Errorf("操作を呼んだ数 = %d, want 1", c)
	}
}

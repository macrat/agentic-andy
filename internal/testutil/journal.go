package testutil

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
)

// Journal は engine.Journal をメモリの中で実装する。
type Journal struct {
	mu     sync.Mutex
	Saved  []byte
	Events []engine.Event
	counts map[string]int
}

func (j *Journal) Save(st *engine.State) error {
	b, err := json.Marshal(st)
	j.mu.Lock()
	j.Saved = b
	j.mu.Unlock()
	return err
}

func (j *Journal) Log(e engine.Event) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.Events = append(j.Events, e)
	if e.Kind == engine.EventOp {
		if j.counts == nil {
			j.counts = map[string]int{}
		}
		j.counts[e.Step]++
	}
	return nil
}

func (j *Journal) CountSince(step string, since time.Time) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.counts[step], nil
}

// Restore は最後に保存した状態を読み直す(アプリを起動し直したときと同じ)。
func (j *Journal) Restore(t testing.TB) *engine.State {
	t.Helper()
	var st engine.State
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := json.Unmarshal(j.Saved, &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

// Parse はシナリオを読む。エラーがあればテストを止める。
func Parse(t testing.TB, src string) *scenario.Scenario {
	t.Helper()
	s, err := scenario.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Machine は静的チェックを通したうえで、実行の準備をする。
func Machine(t testing.TB, s *scenario.Scenario, cat engine.Catalog, svc engine.Services) (*engine.Machine, *Journal) {
	t.Helper()
	if r := scenario.Check(s, cat, scenario.CheckOptions{}); !r.OK() {
		t.Fatal(r.Err())
	}
	j := &Journal{}
	env := &engine.Env{WorkDir: t.TempDir(), Services: svc}
	t.Cleanup(func() { env.Close() })
	return &engine.Machine{Scenario: s, Ops: cat, State: engine.NewState(s, nil), Journal: j, Env: env}, j
}

// Run はシナリオを最後まで実行する。
func Run(t testing.TB, s *scenario.Scenario, cat engine.Catalog, svc engine.Services) (engine.Outcome, *Journal) {
	t.Helper()
	m, j := Machine(t, s, cat, svc)
	return m.Run(context.Background()), j
}

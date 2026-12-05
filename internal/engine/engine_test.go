package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

type memJournal struct {
	saved  []byte
	events []engine.Event
	counts map[string]int
}

func (j *memJournal) Save(st *engine.State) error {
	b, err := json.Marshal(st)
	j.saved = b
	return err
}

func (j *memJournal) Log(e engine.Event) error {
	j.events = append(j.events, e)
	if e.Kind == "op" {
		if j.counts == nil {
			j.counts = map[string]int{}
		}
		j.counts[e.Step]++
	}
	return nil
}

func (j *memJournal) CountSince(step string, since time.Time) (int, error) { return j.counts[step], nil }

// restore は最後に保存した状態を読み直す(アプリを起動し直したときと同じ)。
func (j *memJournal) restore(t *testing.T) *engine.State {
	t.Helper()
	var st engine.State
	if err := json.Unmarshal(j.saved, &st); err != nil {
		t.Fatal(err)
	}
	return &st
}

// flaky は fails が真の間は失敗する操作。
type flaky struct{ fails bool }

func (f *flaky) op() *engine.Op {
	return &engine.Op{
		OpSpec: &scenario.OpSpec{Name: "test.flaky", Args: []scenario.ArgSpec{{Name: "value"}}, Output: scenario.TUnknown},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			if f.fails {
				return nil, errors.New("まだ失敗します")
			}
			return args["value"], nil
		},
	}
}

func catalog(extra ...*engine.Op) engine.Catalog {
	return engine.Catalog{}.Add(core.Ops()...).Add(extra...)
}

func parse(t *testing.T, src string) *scenario.Scenario {
	t.Helper()
	s, err := scenario.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newMachine(t *testing.T, s *scenario.Scenario, cat engine.Catalog, j *memJournal) *engine.Machine {
	t.Helper()
	if r := scenario.Check(s, cat, scenario.CheckOptions{}); !r.OK() {
		t.Fatal(r.Err())
	}
	return &engine.Machine{Scenario: s, Ops: cat, State: engine.NewState(s, nil), Journal: j,
		Env: &engine.Env{WorkDir: t.TempDir(), Services: testutil.NewServices()}}
}

func TestControlFlow(t *testing.T) {
	s := parse(t, `{
		"functions": {"double": {"params": ["x"], "steps": [{"id": "r", "return": "$x * 2"}]}},
		"steps": [
			{"id": "init", "set": {"sum": "0", "seen": "[]"}},
			{"id": "loop", "for": "n", "in": "[1, 2, 3, 4, 5]", "do": [
				{"id": "stop", "if": "$n == 5", "then": [{"id": "brk", "break": true}]},
				{"id": "skip", "if": "$n % 2 == 0", "then": [], "else": [
					{"id": "dbl", "call": "double", "with": {"x": "$n"}, "as": "d"},
					{"id": "add", "set": {"sum": "$sum + $d", "seen": "$seen + [$n]"}}
				]}
			]},
			{"id": "w", "while": "$sum < 20", "do": [{"id": "inc", "set": {"sum": "$sum + 1"}}]}
		],
		"output": "{sum: $sum, seen: $seen}"
	}`)
	j := &memJournal{}
	out := newMachine(t, s, catalog(), j).Run(context.Background())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	want := map[string]any{"sum": 20.0, "seen": []any{1.0, 3.0}}
	if !reflect.DeepEqual(out.Output, want) {
		t.Fatalf("got %#v", out.Output)
	}
}

func TestResumeAfterFailure(t *testing.T) {
	f := &flaky{fails: true}
	cat := catalog(f.op())
	s := parse(t, `{"steps": [
		{"id": "a", "set": {"items": "[10, 20, 30]", "got": "[]"}},
		{"id": "l", "for": "x", "in": "$items", "do": [
			{"id": "f", "op": "test.flaky", "with": {"value": "$x"}, "as": "v"},
			{"id": "g", "set": {"got": "$got + [$v]"}}
		]}
	], "output": "$got"}`)
	j := &memJournal{}
	m := newMachine(t, s, cat, j)
	out := m.Run(context.Background())
	if out.Status != engine.Failed || out.Step != "f" {
		t.Fatalf("%+v", out)
	}
	// 起動し直して、止まった所から続ける。
	f.fails = false
	m2 := &engine.Machine{Scenario: s, Ops: cat, State: j.restore(t), Journal: j, Env: m.Env}
	out = m2.Run(context.Background())
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, []any{10.0, 20.0, 30.0}) {
		t.Fatalf("%+v", out)
	}
}

func TestResumeOnFixedVersion(t *testing.T) {
	s := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "b", "fail": "\"直してください\""},
		{"id": "c", "set": {"n": "$n + 1"}}
	], "output": "$n"}`)
	j := &memJournal{}
	m := newMachine(t, s, catalog(), j)
	if out := m.Run(context.Background()); out.Status != engine.Failed || out.Step != "b" {
		t.Fatalf("%+v", out)
	}
	failed := j.saved
	fixed := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "b", "set": {"n": "$n + 10"}},
		{"id": "c", "set": {"n": "$n + 1"}}
	], "output": "$n"}`)
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: j.restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != 12.0 {
		t.Fatalf("%+v", out)
	}
	// 止まった手順がなくなったシナリオでは再開できない。
	gone := parse(t, `{"steps": [{"id": "z", "set": {"n": "0"}}]}`)
	j.saved = failed
	m3 := &engine.Machine{Scenario: gone, Ops: catalog(), State: j.restore(t), Journal: j, Env: m.Env}
	if out := m3.Run(context.Background()); out.Status != engine.Failed || !strings.Contains(out.Error, "止まった位置") {
		t.Fatalf("%+v", out)
	}
}

func TestUncertainSendIsNotRepeated(t *testing.T) {
	cat := catalog()
	s := parse(t, `{"steps": [
		{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	j := &memJournal{}
	m := newMachine(t, s, cat, j)
	// 手順 s の送信中にアプリが落ちた状態を作る。
	m.State.Pending = "s"
	m.Run(context.Background())
	svc := m.Env.Services.(*testutil.Services)
	if _, ok, _ := svc.StoreGet("k"); ok {
		t.Fatal("送信の途中で止まった手順をもう一度実行しました")
	}
	if v, _, _ := svc.StoreGet("k2"); v != 2.0 {
		t.Fatalf("次の手順が実行されていません: %v", v)
	}
	if j.events[0].Kind != "uncertain" {
		t.Fatalf("%+v", j.events)
	}
}

func TestWaitAndResume(t *testing.T) {
	s := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "w", "op": "time.sleep", "args": {"seconds": 3600}},
		{"id": "b", "set": {"n": "$n + 1"}}
	], "output": "$n"}`)
	j := &memJournal{}
	m := newMachine(t, s, catalog(), j)
	out := m.Run(context.Background())
	if out.Status != engine.Waiting || out.WaitUntil.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(), State: j.restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != 2.0 {
		t.Fatalf("%+v", out)
	}
}

func TestLimit(t *testing.T) {
	s := parse(t, `{"steps": [
		{"id": "l", "for": "i", "in": "[1,2,3]", "do": [
			{"id": "s", "op": "store.set", "with": {"key": "\"k\\($i)\"", "value": "$i"}, "limit": {"max": 2, "per": "day"}}
		]}
	]}`)
	j := &memJournal{}
	out := newMachine(t, s, catalog(), j).Run(context.Background())
	if out.Status != engine.Failed || out.Step != "s" || !strings.Contains(out.Error, "上限") {
		t.Fatalf("%+v", out)
	}
}

func TestExpressionMustYieldOneValue(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "a", "set": {"x": "(1, 2)"}}]}`)
	out := newMachine(t, s, catalog(), &memJournal{}).Run(context.Background())
	if out.Status != engine.Failed || !strings.Contains(out.Error, "複数") {
		t.Fatalf("%+v", out)
	}
}

func TestCancel(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "w", "while": "true", "do": [{"id": "a", "set": {"x": "1"}}]}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	out := newMachine(t, s, catalog(), &memJournal{}).Run(ctx)
	if out.Status != engine.Canceled {
		t.Fatalf("%+v", out)
	}
}

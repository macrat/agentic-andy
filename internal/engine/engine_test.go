package engine_test

import (
	"context"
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

func parse(t *testing.T, src string) *scenario.Scenario { return testutil.Parse(t, src) }

func newMachine(t *testing.T, s *scenario.Scenario, cat engine.Catalog) (*engine.Machine, *testutil.Journal) {
	return testutil.Machine(t, s, cat, testutil.NewServices())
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
	mm, _ := newMachine(t, s, catalog())
	out := mm.Run(context.Background())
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
	m, j := newMachine(t, s, cat)
	out := m.Run(context.Background())
	if out.Status != engine.Failed || out.Step != "f" {
		t.Fatalf("%+v", out)
	}
	// 起動し直して、止まった所から続ける。
	f.fails = false
	m2 := &engine.Machine{Scenario: s, Ops: cat, State: j.Restore(t), Journal: j, Env: m.Env}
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
	m, j := newMachine(t, s, catalog())
	if out := m.Run(context.Background()); out.Status != engine.Failed || out.Step != "b" {
		t.Fatalf("%+v", out)
	}
	failed := j.Saved
	fixed := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "b", "set": {"n": "$n + 10"}},
		{"id": "c", "set": {"n": "$n + 1"}}
	], "output": "$n"}`)
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != 12.0 {
		t.Fatalf("%+v", out)
	}
	// 止まった手順がなくなったシナリオでは再開できない。
	gone := parse(t, `{"steps": [{"id": "z", "set": {"n": "0"}}]}`)
	j.Saved = failed
	m3 := &engine.Machine{Scenario: gone, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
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
	m, j := newMachine(t, s, cat)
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
	if j.Events[0].Kind != "uncertain" {
		t.Fatalf("%+v", j.Events)
	}
}

// 送る操作が何も送らずに失敗したときは、再開するとその手順をやり直す。送ったあとで失敗したときはやり直さない。
func TestFailedSendIsRetriedOnlyIfNothingWasSent(t *testing.T) {
	for _, sentBeforeError := range []bool{false, true} {
		calls := 0
		flaky := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
			Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
				calls++
				if calls == 1 {
					if sentBeforeError {
						c.Sent("https://example.com", "送信")
					}
					return nil, errors.New("失敗")
				}
				return "ok", nil
			}}
		s := parse(t, `{"steps": [{"id": "s", "op": "test.send", "as": "r"}], "output": "$r"}`)
		m, j := newMachine(t, s, catalog(flaky))
		if out := m.Run(context.Background()); out.Status != engine.Failed {
			t.Fatalf("%+v", out)
		}
		m2 := &engine.Machine{Scenario: s, Ops: catalog(flaky), State: j.Restore(t), Journal: j, Env: m.Env}
		out := m2.Run(context.Background())
		if sentBeforeError && (calls != 1 || out.Output != nil) {
			t.Fatalf("送ったあとで失敗した手順をやり直しました: calls=%d %+v", calls, out)
		}
		if !sentBeforeError && (calls != 2 || out.Output != "ok") {
			t.Fatalf("何も送らずに失敗した手順をやり直していません: calls=%d %+v", calls, out)
		}
	}
}

func TestWaitAndResume(t *testing.T) {
	s := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "w", "op": "time.sleep", "args": {"seconds": 3600}},
		{"id": "b", "set": {"n": "$n + 1"}}
	], "output": "$n"}`)
	m, j := newMachine(t, s, catalog())
	out := m.Run(context.Background())
	if out.Status != engine.Waiting || out.WaitUntil.Before(time.Now().Add(59*time.Minute)) {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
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
	mm, _ := newMachine(t, s, catalog())
	out := mm.Run(context.Background())
	if out.Status != engine.Failed || out.Step != "s" || !strings.Contains(out.Error, "上限") {
		t.Fatalf("%+v", out)
	}
}

func TestExpressionMustYieldOneValue(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "a", "set": {"x": "(1, 2)"}}]}`)
	mm, _ := newMachine(t, s, catalog())
	out := mm.Run(context.Background())
	if out.Status != engine.Failed || !strings.Contains(out.Error, "複数") {
		t.Fatalf("%+v", out)
	}
}

func TestCancel(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "w", "while": "true", "do": [{"id": "a", "set": {"x": "1"}}]}]}`)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	mm, _ := newMachine(t, s, catalog())
	out := mm.Run(ctx)
	if out.Status != engine.Canceled {
		t.Fatalf("%+v", out)
	}
}

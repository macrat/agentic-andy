package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// fixture は呼ばれた回数を数える試験用の操作を持つ。
type fixture struct {
	mu    sync.Mutex
	calls map[string]int
	// failing の値を渡された t.effect は失敗する。
	failing string
	active  atomic.Int32
	peak    atomic.Int32
	catalog *op.Catalog
	secrets *secrets.Memory
	gate    chan struct{}
}

func newFixture() *fixture {
	f := &fixture{calls: map[string]int{}, secrets: &secrets.Memory{}}
	count := func(name string, c *op.Call) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls[name+":"+fmt.Sprint(c.Args["value"])]++
	}
	f.catalog = op.NewCatalog(op.Family{Specs: []*op.Spec{
		{Name: "t.echo", Traceless: true, Args: []*op.Arg{{Name: "value"}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			count("echo", c)
			return c.Args["value"], nil
		}},
		{Name: "t.effect", Effect: true, Traceless: true, Args: []*op.Arg{{Name: "value"}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			count("effect", c)
			n := f.active.Add(1)
			defer f.active.Add(-1)
			for p := f.peak.Load(); n > p && !f.peak.CompareAndSwap(p, n); p = f.peak.Load() {
			}
			if f.gate != nil {
				<-f.gate
			}
			if fmt.Sprint(c.Args["value"]) == f.failing {
				return nil, errors.New("失敗しました")
			}
			return c.Args["value"], nil
		}},
		{Name: "t.send", Effect: true, Args: []*op.Arg{{Name: "value"}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			count("send", c)
			return c.Args["value"], nil
		}},
		{Name: "t.nav", Effect: true, Navigate: "nav", Args: []*op.Arg{{Name: "value"}, {Name: "nav", Kind: op.Literal, Optional: true}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			count("nav", c)
			return nil, nil
		}},
		{Name: "t.login", Args: []*op.Arg{{Name: "fill", Kind: op.Fill}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
			pw, err := c.Env.Reveal(ctx, op.FillFields(c.Args["fill"])[0].Value, "https://a.example")
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("パスワード %s は違います", pw)
		}},
		{Name: "t.number", Args: []*op.Arg{{Name: "value", Schema: map[string]any{"type": "number"}}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			return c.Args["value"], nil
		}},
	}})
	return f
}

func (f *fixture) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[key]
}

func (f *fixture) load(t *testing.T, src string) *scenario.Scenario {
	t.Helper()
	s, err := scenario.Load([]byte(src), f.catalog)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *fixture) run(t *testing.T, s *scenario.Scenario, j runner.Journal, params map[string]any) (any, error) {
	t.Helper()
	r := &runner.Runner{
		Scenario: s,
		Journal:  j,
		Env:      &op.Env{Secrets: f.secrets},
		Now:      func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
		Sleep:    func(context.Context, time.Time) error { return nil },
	}
	return r.Run(context.Background(), params)
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRunControlFlow(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{
		"params": {"items": {}},
		"functions": {"double": {"params": {"x": {}}, "steps": [], "output": {"$add": [{"$ref": "x"}, {"$ref": "x"}]}}},
		"steps": [
			{"id": "each", "foreach": {"$ref": "items"}, "as": "item", "steps": [
				{"id": "d", "call": "double", "args": {"x": {"$ref": "item"}}},
				{"id": "big", "if": {"$gt": [{"$ref": "d"}, 2]},
					"then": {"steps": [{"id": "e", "op": "t.echo", "args": {"value": "big"}}], "output": {"$ref": "e"}},
					"else": {"steps": [], "output": "small"}}
			], "output": {"$ref": "big"}},
			{"id": "none", "if": false, "then": {"steps": [], "output": 1}},
			{"id": "count", "while": {"$lt": [{"$ref": "n"}, 3]}, "state": 0, "as": "n", "steps": [], "next": {"$add": [{"$ref": "n"}, 1]}},
			{"id": "caught", "try": [{"id": "boom", "fail": "だめ"}]},
			{"id": "fine", "try": [{"id": "v", "op": "t.echo", "args": {"value": 5}}], "output": {"$ref": "v"}}
		],
		"output": [{"$ref": "each"}, {"$ref": "none"}, {"$ref": "count"}, {"$ref": "caught"}, {"$ref": "fine"}]
	}`)
	out, err := f.run(t, s, &runner.MemoryJournal{}, map[string]any{"items": []any{1.0, 2.0}})
	if err != nil {
		t.Fatal(err)
	}
	want := `[["small","big"],null,3,{"error":"だめ","ok":false},{"ok":true,"value":5}]`
	if got := asJSON(t, out); got != want {
		t.Errorf("output = %s, want %s", got, want)
	}
}

func TestResumeSkipsRecordedSteps(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{"steps": [
		{"id": "each", "foreach": ["x", "y", "z"], "as": "v", "steps": [
			{"id": "send", "op": "t.effect", "args": {"value": {"$ref": "v"}}}
		], "output": {"$ref": "send"}}
	], "output": {"$ref": "each"}}`)
	j := &runner.MemoryJournal{}
	f.failing = "y"
	if _, err := f.run(t, s, j, nil); err == nil || !strings.Contains(err.Error(), "失敗しました") {
		t.Fatalf("err = %v", err)
	}
	f.failing = ""
	out, err := f.run(t, s, j, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, out); got != `["x","y","z"]` {
		t.Errorf("output = %s", got)
	}
	for key, want := range map[string]int{"effect:x": 1, "effect:y": 2, "effect:z": 1} {
		if got := f.count(key); got != want {
			t.Errorf("%s called %d times, want %d", key, got, want)
		}
	}
}

func TestInterruptedEffectIsNotRetriedOrCaught(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{"steps": [
		{"id": "attempt", "try": [{"id": "send", "op": "t.effect", "args": {"value": "x"}}]}
	]}`)
	j := &runner.MemoryJournal{}
	f.gate = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() {
		r := &runner.Runner{Scenario: s, Journal: j, Env: &op.Env{}}
		_, err := r.Run(ctx, nil)
		done <- err
	}()
	// 操作が動いている間に、記録を写して止まったことにする
	for f.active.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	snapshot := &runner.MemoryJournal{Entries: map[string]json.RawMessage{}}
	for k, v := range j.Entries {
		snapshot.Entries[k] = v
	}
	cancel()
	close(f.gate)
	<-done
	f.gate = nil

	_, err := f.run(t, s, snapshot, nil)
	var interrupted *runner.Interrupted
	if !errors.As(err, &interrupted) {
		t.Fatalf("err = %v, want Interrupted", err)
	}
	var se *runner.StepError
	if !errors.As(err, &se) || se.Path != "/steps/0/try/0" {
		t.Errorf("path = %v", err)
	}
	if got := f.count("effect:x"); got != 1 {
		t.Errorf("called %d times", got)
	}
	// 動いていなかったと直せば、動かし直す
	if err := runner.ResolveEffect(snapshot, interrupted.Key, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t, s, snapshot, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.count("effect:x"); got != 2 {
		t.Errorf("called %d times", got)
	}
}

func TestConcurrency(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{"steps": [
		{"id": "each", "foreach": [1, 2, 3, 4, 5, 6], "as": "v", "concurrency": 3, "steps": [
			{"id": "send", "op": "t.effect", "args": {"value": {"$ref": "v"}}}
		], "output": {"$ref": "send"}}
	], "output": {"$ref": "each"}}`)
	out, err := f.run(t, s, &runner.MemoryJournal{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, out); got != `[1,2,3,4,5,6]` {
		t.Errorf("output = %s", got)
	}
	if p := f.peak.Load(); p > 3 {
		t.Errorf("peak = %d", p)
	}
}

func TestStopsStartingAfterFailure(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.failing = "1"
	s := f.load(t, `{"steps": [
		{"id": "each", "foreach": [1, 2, 3], "as": "v", "steps": [
			{"id": "send", "op": "t.effect", "args": {"value": {"$ref": "v"}}}
		]}
	]}`)
	if _, err := f.run(t, s, &runner.MemoryJournal{}, nil); err == nil {
		t.Fatal("no error")
	}
	if f.count("effect:2")+f.count("effect:3") != 0 {
		t.Error("started after failure")
	}
}

func TestWaitDeadlineIsRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{"steps": [{"id": "w", "wait": "P3D"}]}`)
	j := &runner.MemoryJournal{}
	var until []time.Time
	for i := range 2 {
		r := &runner.Runner{
			Scenario: s, Journal: j, Env: &op.Env{},
			Now: func() time.Time { return time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC) },
			Sleep: func(_ context.Context, t time.Time) error {
				until = append(until, t)
				return nil
			},
		}
		if _, err := r.Run(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
	}
	want := time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC)
	if len(until) != 2 || !until[0].Equal(want) || !until[1].Equal(want) {
		t.Errorf("until = %v", until)
	}
}

func TestSecretIsRedacted(t *testing.T) {
	t.Parallel()
	f := newFixture()
	f.secrets.Set(context.Background(), "https://a.example", "pw", "hunter2")
	s := f.load(t, `{"steps": [{"id": "l", "op": "t.login", "args": {"fill": [{"selector": "pw", "value": {"$secret": "pw"}}]}}]}`)
	_, err := f.run(t, s, &runner.MemoryJournal{}, nil)
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "***") {
		t.Errorf("err = %v", err)
	}
}

func TestErrorPath(t *testing.T) {
	t.Parallel()
	f := newFixture()
	s := f.load(t, `{
		"functions": {"f": {"steps": [{"id": "n", "op": "t.number", "args": {"value": "x"}}]}},
		"steps": [{"id": "c", "call": "f"}]}`)
	_, err := f.run(t, s, &runner.MemoryJournal{}, nil)
	var se *runner.StepError
	if !errors.As(err, &se) || se.Path != "/functions/f/steps/0" || !strings.Contains(se.Message, "/value") {
		t.Errorf("err = %#v", err)
	}
}

func TestArgsChangeReruns(t *testing.T) {
	t.Parallel()
	f := newFixture()
	j := &runner.MemoryJournal{}
	for _, v := range []string{"a", "b", "a"} {
		s := f.load(t, `{"params": {"v": {}}, "steps": [{"id": "e", "op": "t.echo", "args": {"value": {"$ref": "v"}}}]}`)
		if _, err := f.run(t, s, j, map[string]any{"v": v}); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual([]int{f.count("echo:a"), f.count("echo:b")}, []int{1, 1}) {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestTrialSkipsSends(t *testing.T) {
	f := newFixture()
	var events []runner.Event
	run := func(src string) (any, error) {
		events = nil
		r := &runner.Runner{
			Scenario: f.load(t, src),
			Journal:  &runner.MemoryJournal{},
			Env:      &op.Env{Secrets: f.secrets},
			Trial:    true,
			Event:    func(e runner.Event) { events = append(events, e) },
		}
		return r.Run(context.Background(), nil)
	}

	out, err := run(`{"steps": [
		{"id": "a", "op": "t.effect", "args": {"value": 1}},
		{"id": "b", "op": "t.send", "args": {"value": {"$ref": "a"}}}
	], "output": {"$ref": "a"}}`)
	if err != nil || out != 1.0 {
		t.Fatalf("out = %v, err = %v", out, err)
	}
	if f.count("effect:1") != 1 || f.count("send:1") != 0 {
		t.Errorf("calls = %v", f.calls)
	}
	if last := events[len(events)-1]; last.Type != "skip" || last.Path != "/steps/1" {
		t.Errorf("events = %+v", events)
	}

	// 読むための印を付けた呼び出しは、ほかの操作で得たデータを渡さない限り動かす。印がなければ動かさない
	f.calls = map[string]int{}
	if _, err := run(`{"steps": [
		{"id": "login", "op": "t.nav", "args": {"value": "literal", "nav": true}},
		{"id": "confirm", "op": "t.nav", "args": {"value": "confirm"}},
		{"id": "read", "op": "t.echo", "args": {"value": "text"}},
		{"id": "post", "op": "t.nav", "args": {"value": {"$ref": "read"}, "nav": true}}
	]}`); err != nil {
		t.Fatal(err)
	}
	if f.count("nav:literal") != 1 || f.count("nav:confirm") != 0 || f.count("nav:text") != 0 {
		t.Errorf("calls = %v", f.calls)
	}

	_, err = run(`{"steps": [
		{"id": "b", "op": "t.send", "args": {"value": 1}},
		{"id": "c", "op": "t.echo", "args": {"value": {"$ref": "b"}}}
	]}`)
	if err == nil || !strings.Contains(err.Error(), "試しに動かしたので t.send は動かしていません") {
		t.Errorf("err = %v", err)
	}
}

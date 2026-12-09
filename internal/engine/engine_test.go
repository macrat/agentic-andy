package engine_test

import (
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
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
	// 止まったステップがなくなったシナリオでは再開できない。
	gone := parse(t, `{"steps": [{"id": "z", "set": {"n": "0"}}]}`)
	j.Saved = failed
	m3 := &engine.Machine{Scenario: gone, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m3.Run(context.Background()); out.Status != engine.Failed || !strings.Contains(out.Error, "止まった位置") {
		t.Fatalf("%+v", out)
	}
}

// AI が止まったステップを消したり置き換えたり、前にステップを足したりして直しても、最後に終えたステップのすぐ後から続ける。
func TestRebaseOntoFixedVersion(t *testing.T) {
	failing := `{"steps": [
		{"id": "a", "set": {"log": "[\"a\"]"}},
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "p", "set": {"log": "$log + [\"p\\($x)\"]"}},
			{"id": "chk", "if": "$x == 2", "then": [{"id": "bad", "fail": "\"壊れています\""}]},
			{"id": "q", "set": {"log": "$log + [\"q\"]"}}
		]},
		{"id": "z", "set": {"log": "$log + [\"z\"]"}}
	], "output": "$log"}`
	for _, c := range []struct {
		name, fixed string
		want        []any
	}{
		{"止まったステップと、それを囲む if を消す", `{"steps": [
			{"id": "a", "set": {"log": "[\"a\"]"}},
			{"id": "l", "for": "x", "in": "[1, 2]", "do": [
				{"id": "p", "set": {"log": "$log + [\"p\"]"}},
				{"id": "q", "set": {"log": "$log + [\"q\"]"}}
			]},
			{"id": "z", "set": {"log": "$log + [\"z\"]"}}
		], "output": "$log"}`, []any{"a", "p1", "q", "p2", "q", "z"}},
		{"止まったステップを別のステップに置き換える", `{"steps": [
			{"id": "a", "set": {"log": "[\"a\"]"}},
			{"id": "l", "for": "x", "in": "[1, 2]", "do": [
				{"id": "p", "set": {"log": "$log + [\"p\"]"}},
				{"id": "chk", "if": "$x == 2", "then": [{"id": "good", "set": {"log": "$log + [\"good\"]"}}]},
				{"id": "q", "set": {"log": "$log + [\"q\"]"}}
			]},
			{"id": "z", "set": {"log": "$log + [\"z\"]"}}
		], "output": "$log"}`, []any{"a", "p1", "q", "p2", "good", "q", "z"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			prev := parse(t, failing)
			m, j := newMachine(t, prev, catalog())
			if out := m.Run(context.Background()); out.Status != engine.Failed || out.Step != "bad" {
				t.Fatalf("%+v", out)
			}
			fixed := parse(t, c.fixed)
			st := j.Restore(t)
			if err := st.Rebase(prev, fixed); err != nil {
				t.Fatal(err)
			}
			m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
			out := m2.Run(context.Background())
			if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, c.want) {
				t.Fatalf("%+v(期待は %v)", out, c.want)
			}
		})
	}
	// 終えたステップがどれも残っていなければ、どこから続けるかわからないので再開を断る。
	prev := parse(t, failing)
	m, j := newMachine(t, prev, catalog())
	m.Run(context.Background())
	gone := parse(t, `{"steps": [{"id": "y", "set": {"log": "[]"}}], "output": "$log"}`)
	if err := j.Restore(t).Rebase(prev, gone); err == nil || !strings.Contains(err.Error(), "どこから続けるか") {
		t.Fatalf("再開を断らない: %v", err)
	}
	// まだ実行していないステップを、終えたステップより前に移したら、飛ばさないよう再開を断る。
	moved := parse(t, `{"steps": [
		{"id": "z", "set": {"log": "$log + [\"z\"]"}},
		{"id": "a", "set": {"log": "[\"a\"]"}},
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [{"id": "p", "set": {"log": "$log"}}]}
	], "output": "$log"}`)
	if err := j.Restore(t).Rebase(prev, moved); err == nil || !strings.Contains(err.Error(), "飛ばします") {
		t.Fatalf("飛ばすステップがあるのに再開を断らない: %v", err)
	}
}

// 終えたステップを並べ替えて止まった位置より後ろに置いても、やり直さない。
func TestRebaseDoesNotRepeatFinishedSteps(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"log": "[\"a\"]"}},
		{"id": "b", "set": {"log": "$log + [\"b\"]"}},
		{"id": "bad", "fail": "\"壊れています\""},
		{"id": "z", "set": {"log": "$log + [\"z\"]"}}
	], "output": "$log"}`)
	m, j := newMachine(t, prev, catalog())
	m.Run(context.Background())
	fixed := parse(t, `{"steps": [
		{"id": "b", "set": {"log": "$log + [\"b\"]"}},
		{"id": "a", "set": {"log": "[\"a\"]"}},
		{"id": "z", "set": {"log": "$log + [\"z\"]"}}
	], "output": "$log"}`)
	st := j.Restore(t)
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, []any{"a", "b", "z"}) {
		t.Fatalf("%+v", out)
	}
}

// 直したシナリオで繰り返しの中を空にしたら、残りの回は繰り返さずに先へ進む。
func TestRebaseOntoEmptiedLoop(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [{"id": "bad", "fail": "\"壊れています\""}]},
		{"id": "z", "set": {"done": "true"}}
	], "output": "$done"}`)
	m, j := newMachine(t, prev, catalog())
	m.Run(context.Background())
	fixed := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": []},
		{"id": "z", "set": {"done": "true"}}
	], "output": "$done"}`)
	st := j.Restore(t)
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != true {
		t.Fatalf("%+v", out)
	}
}

// 終えたステップや送信の途中のステップを、直したシナリオで続きの位置より後ろに移したら、二重に実行しないよう再開を断る。
func TestRebaseRefusesToRepeatMovedSteps(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "c", "if": "true", "then": [
			{"id": "s1", "op": "store.set", "args": {"key": "k1", "value": 1}},
			{"id": "s2", "op": "store.set", "args": {"key": "k2", "value": 2}}
		]},
		{"id": "t", "set": {"n": "2"}}
	]}`)
	m, j := newMachine(t, prev, catalog())
	// s1 を送り終え、s2 の送信中に止まった状態を作る。
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: "t"}, {Block: "c/then", Next: "s2"}}
	m.State.Pending = "s2"
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	flat := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "x", "set": {"n": "3"}},
		{"id": "s1", "op": "store.set", "args": {"key": "k1", "value": 1}},
		{"id": "s2", "op": "store.set", "args": {"key": "k2", "value": 2}},
		{"id": "t", "set": {"n": "2"}}
	]}`)
	if err := j.Restore(t).Rebase(prev, flat); err == nil || !strings.Contains(err.Error(), "二重に") {
		t.Fatalf("移した終えたステップをもう一度実行します: %v", err)
	}
}

// 終えた分岐の中のステップを、直したシナリオで続きの位置より後ろへ出したら、二重に実行しないよう再開を断る。
// まだ実行していない分岐の中のステップを続きの位置より前へ出したら、飛ばさないよう断る。入れ子の列や関数へ移したときも同じ。
func TestRebaseLooksIntoFinishedBlocks(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
		{"id": "b", "set": {"n": "1"}},
		{"id": "c", "set": {"n": "2"}},
		{"id": "d", "if": "true", "then": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
	]}`)
	for _, c := range []struct{ name, fixed, want string }{
		{"終えた分岐から出す", `{"steps": [
			{"id": "a", "if": "true", "then": []},
			{"id": "b", "set": {"n": "1"}},
			{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
		]}`, "二重に実行します"},
		{"まだの分岐から出す", `{"steps": [
			{"id": "a", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
			{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": []}
		]}`, "飛ばします"},
		{"終えたステップを後ろの分岐に入れる", `{"steps": [
			{"id": "a", "if": "true", "then": []},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}},
				{"id": "x", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]}]}
		]}`, "二重に実行します"},
		{"まだのステップを終えた分岐に入れる", `{"steps": [
			{"id": "a", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}},
				{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": []}
		]}`, "飛ばします"},
		{"終えたステップを関数に入れる", `{"functions": {"f": {"steps": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]}},
			"steps": [
			{"id": "a", "if": "true", "then": []},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]},
			{"id": "e", "call": "f"}
		]}`, "二重に実行します"},
		{"終えたステップを関数の分岐に入れる", `{"functions": {"f": {"steps": [{"id": "y", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]}]}},
			"steps": [
			{"id": "a", "if": "true", "then": []},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]},
			{"id": "e", "call": "f"}
		]}`, "二重に実行します"},
		{"まだのステップを前で呼ぶ関数に入れる", `{"functions": {"f": {"steps": [{"id": "send2", "op": "store.set", "args": {"key": "k2", "value": 2}}]}},
			"steps": [
			{"id": "a", "if": "true", "then": [{"id": "send1", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
			{"id": "e", "call": "f"},
			{"id": "b", "set": {"n": "1"}},
			{"id": "c", "set": {"n": "2"}},
			{"id": "d", "if": "true", "then": []}
		]}`, "飛ばします"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j := newMachine(t, prev, catalog())
			m.State.Frames[0].Cursors[0].Next = "c"
			if err := j.Save(m.State); err != nil {
				t.Fatal(err)
			}
			if err := j.Restore(t).Rebase(prev, parse(t, c.fixed)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("再開を断らない: %v", err)
			}
		})
	}
}

// まだ実行していないステップを、続きの位置より後ろで分岐や関数に入れる直し方はそのまま続ける。
func TestRebaseAllowsWrappingStepsAhead(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "c", "set": {"n": "2"}},
		{"id": "d", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "e", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors[0].Next = "c"
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	fixed := parse(t, `{"functions": {"f": {"steps": [{"id": "e", "op": "store.set", "args": {"key": "k2", "value": 2}}]}},
		"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "c", "set": {"n": "2"}},
		{"id": "g", "if": "true", "then": [{"id": "d", "op": "store.set", "args": {"key": "k", "value": 1}}]},
		{"id": "h", "call": "f"}
	]}`)
	st := j.Restore(t)
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	if pos := st.Position(); pos != "c" {
		t.Fatal(pos)
	}
}

// 分岐の中で止まったとき、その分岐の中で順番を入れ替えて、まだ実行していないステップを続きの位置より前に出したら、飛ばさないよう断る。
func TestRebaseRefusesToSkipReorderedStepsInBranch(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "d", "if": "true", "then": [
			{"id": "s1", "op": "store.set", "args": {"key": "k1", "value": 1}},
			{"id": "s2", "op": "store.set", "args": {"key": "k2", "value": 2}},
			{"id": "s3", "op": "store.set", "args": {"key": "k3", "value": 3}}
		]}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: ""}, {Block: "d/then", Next: "s2"}}
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	fixed := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "d", "if": "true", "then": [
			{"id": "s2", "op": "store.set", "args": {"key": "k2", "value": 2}},
			{"id": "s1", "op": "store.set", "args": {"key": "k1", "value": 1}},
			{"id": "s3", "op": "store.set", "args": {"key": "k3", "value": 3}}
		]}
	]}`)
	if err := j.Restore(t).Rebase(prev, fixed); err == nil || !strings.Contains(err.Error(), "飛ばします") {
		t.Fatalf("入れ替えたステップを飛ばします: %v", err)
	}
}

// これから呼ぶはずだった呼び出しを消す直し方や、終えた呼び出しの関数をもう一度呼ぶ直し方はそのまま続ける。
// 終えた呼び出しで実行した関数のステップを、続きの位置より後ろへ出したら、二重に実行しないよう断る。
func TestRebaseFollowsCalls(t *testing.T) {
	prev := parse(t, `{"functions": {
			"f": {"steps": [{"id": "x", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
			"g": {"steps": [{"id": "y", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
		},
		"steps": [
		{"id": "e", "call": "f"},
		{"id": "c", "set": {"n": "1"}},
		{"id": "h", "call": "g"}
	]}`)
	for _, c := range []struct{ name, fixed, want string }{
		{"これから呼ぶ呼び出しを消す", `{"functions": {
				"f": {"steps": [{"id": "x", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
				"g": {"steps": [{"id": "y", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
			},
			"steps": [
			{"id": "e", "call": "f"},
			{"id": "c", "set": {"n": "1"}}
		]}`, ""},
		{"終えた関数をもう一度呼ぶ", `{"functions": {
				"f": {"steps": [{"id": "x", "op": "store.set", "args": {"key": "k1", "value": 1}}]},
				"g": {"steps": [{"id": "y", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
			},
			"steps": [
			{"id": "e", "call": "f"},
			{"id": "c", "set": {"n": "1"}},
			{"id": "h", "call": "g"},
			{"id": "e2", "call": "f"}
		]}`, ""},
		{"終えた関数のステップを後ろへ出す", `{"functions": {
				"f": {"steps": []},
				"g": {"steps": [{"id": "y", "op": "store.set", "args": {"key": "k2", "value": 2}}]}
			},
			"steps": [
			{"id": "e", "call": "f"},
			{"id": "c", "set": {"n": "1"}},
			{"id": "x", "op": "store.set", "args": {"key": "k1", "value": 1}},
			{"id": "h", "call": "g"}
		]}`, "二重に実行します"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j := newMachine(t, prev, catalog())
			m.State.Frames[0].Cursors[0].Next = "c"
			if err := j.Save(m.State); err != nil {
				t.Fatal(err)
			}
			err := j.Restore(t).Rebase(prev, parse(t, c.fixed))
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Fatalf("want %q: %v", c.want, err)
			}
		})
	}
}

// 送信の途中で止まったステップを、直したシナリオで消したり id を変えたりしたら、置き換えたステップで二重に送らないよう再開を断る。
// id を残していれば、送信済みとみなして次から続ける。
func TestRebaseKeepsTheUncertainSend(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	for _, c := range []struct {
		name, fixed string
		ok          bool
	}{
		{"id を変える", `{"steps": [
			{"id": "a", "set": {"n": "1"}},
			{"id": "s2", "op": "store.set", "args": {"key": "k", "value": 1}},
			{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
		]}`, false},
		{"id を残す", `{"steps": [
			{"id": "a", "set": {"n": "1"}},
			{"id": "s", "op": "store.set", "args": {"key": "k", "value": 10}},
			{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
		]}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, j := newMachine(t, prev, catalog())
			// ステップ s の送信中にアプリが落ちた状態を作る。
			m.State.Frames[0].Cursors[0].Next = "s"
			m.State.Pending = "s"
			if err := j.Save(m.State); err != nil {
				t.Fatal(err)
			}
			fixed := parse(t, c.fixed)
			st := j.Restore(t)
			if err := st.Rebase(prev, fixed); !c.ok {
				if err == nil || !strings.Contains(err.Error(), "二重に送らない") {
					t.Fatalf("再開を断らない: %v", err)
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
			out := m2.Run(context.Background())
			svc := m.Env.Services.(*testutil.Services)
			if _, ok, _ := svc.StoreGet("k"); ok {
				t.Fatal("送信の途中で止まったステップをもう一度送りました")
			}
			if c.ok && out.Status != engine.Succeeded {
				t.Fatalf("%+v", out)
			}
			if !c.ok && (out.Status != engine.Failed || !strings.Contains(out.Error, "二重に送らない")) {
				t.Fatalf("%+v", out)
			}
		})
	}
}

// 送信の途中で止まったステップの分岐を消して、ステップを外へ出したら、二重に送らないよう再開しない。
func TestRebaseRefusesToMovePendingOutOfRemovedBlock(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "b", "if": "true", "then": [{"id": "p", "op": "store.set", "args": {"key": "k", "value": 1}}, {"id": "q", "set": {"m": "1"}}]},
		{"id": "c", "set": {"o": "1"}}
	]}`)
	fixed := parse(t, `{"steps": [
		{"id": "a", "set": {"n": "1"}},
		{"id": "x", "set": {"m": "1"}},
		{"id": "p", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "c", "set": {"o": "1"}}
	]}`)
	st := engine.NewState(prev, nil)
	st.Frames[0].Cursors = []*engine.Cursor{{Block: "main", Next: "c"}, {Block: "b/then", Next: "p"}}
	st.Pending = "p"
	if err := st.Rebase(prev, fixed); err == nil || !strings.Contains(err.Error(), "二重に送らない") {
		t.Fatalf("再開を断らない: %v", err)
	}
}

func TestUncertainSendIsNotRepeated(t *testing.T) {
	cat := catalog()
	s := parse(t, `{"steps": [
		{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	m, j := newMachine(t, s, cat)
	// ステップ s の送信中にアプリが落ちた状態から再開し、s を数えて越えたことを残したところでまた落ちる。
	m.State.Pending = "s"
	m.Journal = &crashAfterOp{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	if !slices.ContainsFunc(j.Events, func(e engine.Event) bool { return e.Kind == engine.EventUncertain }) {
		t.Fatalf("%+v", j.Events)
	}
	m2 := &engine.Machine{Scenario: s, Ops: cat, State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	svc := m.Env.Services.(*testutil.Services)
	if _, ok, _ := svc.StoreGet("k"); ok {
		t.Fatal("送信の途中で止まったステップをもう一度実行しました")
	}
	if v, _, _ := svc.StoreGet("k2"); v != 2.0 {
		t.Fatalf("次のステップが実行されていません: %v", v)
	}
	// 送ったものとして、上限の回数に一度だけ数える。
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// 送信の途中で止まったのが最後のステップなら、次のステップの前の保存がないまま終わることがあるので、越えたことを再開ですぐ残す。
func TestUncertainLastSendIsNotRepeated(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}}], "output": "\"x\" | tonumber"}`)
	m, j := newMachine(t, s, catalog())
	m.State.Pending = "s"
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m2 := &engine.Machine{Scenario: s, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
		if out := m2.Run(context.Background()); out.Status != engine.Failed {
			t.Fatalf("%+v", out)
		}
	}
	if _, ok, _ := m.Env.Services.(*testutil.Services).StoreGet("k"); ok {
		t.Fatal("送信の途中で止まったステップをもう一度実行しました")
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// 送ってから失敗したステップは、再開しても上限の回数に二度数えない。
func TestSentThenFailedIsCountedOnce(t *testing.T) {
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			c.Sent("https://example.com", "送信")
			return nil, errors.New("500 Internal Server Error")
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send"}, {"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog(send))
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// opLogFailsOnce は、上限の回数に数える記録(op)だけを一度書けない Journal。
type opLogFailsOnce struct {
	*testutil.Journal
	failed bool
}

func (j *opLogFailsOnce) Log(e engine.Event) error {
	if e.Kind == engine.EventOp && !j.failed {
		j.failed = true
		return errors.New("disk full")
	}
	return j.Journal.Log(e)
}

// 送り終えたのに上限の回数に数える記録を残せなければ、再開で数える(送ったかどうか分からないとはしない)。
func TestUncountedSendIsCountedOnResume(t *testing.T) {
	calls := 0
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send"}, {"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog(send))
	m.Journal = &opLogFailsOnce{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || calls != 1 {
		t.Fatalf("calls=%d %+v", calls, out)
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
	for _, e := range j.Events {
		if e.Kind == engine.EventUncertain {
			t.Fatalf("送り終えたステップを、送ったか分からないとしました: %+v", e)
		}
	}
}

// 数えられなかったのが最後のステップなら、次のステップの前の保存がないまま終わることがあるので、数えたことを再開ですぐ残す。
func TestUncountedLastSendIsCountedOnce(t *testing.T) {
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send"}], "output": "\"x\" | tonumber"}`)
	m, j := newMachine(t, s, catalog(send))
	m.Journal = &opLogFailsOnce{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	for range 2 {
		m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: j.Restore(t), Journal: j, Env: m.Env}
		if out := m2.Run(context.Background()); out.Status != engine.Failed {
			t.Fatalf("%+v", out)
		}
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// 送ったあとで止まったステップの結果は分からないので、結果を変数に入れるステップなら、結果がないまま先へ進まない。
// as を外して直せば、送信済みとみなして続ける。
func TestUncertainSendWithResultStops(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}, "as": "r"},
		{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Pending = "s"
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	out := m.Run(context.Background())
	svc := m.Env.Services.(*testutil.Services)
	if out.Status != engine.Failed || out.Step != "s" || !strings.Contains(out.Error, "結果 r がありません") {
		t.Fatalf("%+v", out)
	}
	if _, ok, _ := svc.StoreGet("k"); ok {
		t.Fatal("もう一度送りました")
	}
	if _, ok, _ := svc.StoreGet("k2"); ok {
		t.Fatal("結果がないまま先へ進みました")
	}
	fixed := parse(t, `{"steps": [
		{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}},
		{"id": "t", "op": "store.set", "args": {"key": "k2", "value": 2}}
	]}`)
	st := j.Restore(t)
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if _, ok, _ := svc.StoreGet("k"); ok {
		t.Fatal("直したあとにもう一度送りました")
	}
}

// 送る操作が何も送らずに失敗したときは、再開するとそのステップをやり直す。送ったあとで失敗したときはやり直さない。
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
			t.Fatalf("送ったあとで失敗したステップをやり直しました: calls=%d %+v", calls, out)
		}
		if !sentBeforeError && (calls != 2 || out.Output != "ok") {
			t.Fatalf("何も送らずに失敗したステップをやり直していません: calls=%d %+v", calls, out)
		}
	}
}

// LLM のように、ツールのシナリオを通してだけ送る操作は、問い合わせの途中で止まっても再開でやり直す。
// ツールのシナリオが送り始めたら、そのステップを送信の途中として保存し、再開で二重に送らない。
func TestToolScenarioSendMarksTheCallerPending(t *testing.T) {
	var j *testutil.Journal
	seen := ""
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			seen = j.Restore(t).Pending
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	sub := parse(t, `{"steps": [{"id": "x", "op": "test.send"}]}`)
	asks := 0
	useTool := true
	cancel := func() {}
	ask := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ask"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			asks++
			if asks == 1 && !useTool {
				cancel() // 問い合わせの途中でアプリを終えた
				return nil, ctx.Err()
			}
			if useTool {
				if out := c.RunScenario(ctx, sub, catalog(send)); out.Status != engine.Succeeded {
					return nil, errors.New(out.Error)
				}
			}
			return "answer", nil
		}}
	s := parse(t, `{"steps": [{"id": "ask", "op": "test.ask", "as": "a"}], "output": "$a"}`)

	m, jj := newMachine(t, s, catalog(ask))
	j = jj
	if out := m.Run(context.Background()); out.Status != engine.Succeeded || seen != "ask" {
		t.Fatalf("ツールのシナリオが送る前に、呼んだステップを送信の途中として保存していません: %q %+v", seen, out)
	}

	asks, useTool = 0, false
	ctx, stop := context.WithCancel(context.Background())
	cancel = stop
	m, j = newMachine(t, s, catalog(ask))
	if out := m.Run(ctx); out.Status != engine.Canceled {
		t.Fatalf("%+v", out)
	}
	if p := j.Restore(t).Pending; p != "" {
		t.Fatalf("何も送っていないのに送信の途中になっています: %q", p)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(ask), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != "answer" || asks != 2 {
		t.Fatalf("問い合わせをやり直していません: asks=%d %+v", asks, out)
	}

	// ツールのシナリオの送る操作を終えてから止まったとき、その操作が送ったなら(Sent を呼んだなら)、
	// 二重に送らないよう送信の途中のままにする。送らずに終えたか、送る前に失敗したか止められたなら、
	// 何も送っていないので再開でやり直す。
	for _, c := range []struct {
		name    string
		run     func(ctx context.Context, stop func()) error
		pending string
	}{
		{"送って成功した", func(context.Context, func()) error { return nil }, "ask"},
		{"何も送らずに成功した", func(context.Context, func()) error { return errNothingToSend }, ""},
		{"送ってから失敗した", func(context.Context, func()) error { return errSentThenFailed }, "ask"},
		{"送る前に失敗した", func(context.Context, func()) error { return errors.New("要素が見つかりません") }, ""},
		{"送る前に止められた", func(ctx context.Context, stop func()) error { stop(); return ctx.Err() }, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			op := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
				Run: func(ctx context.Context, call *engine.Call, args map[string]any) (any, error) {
					err := c.run(ctx, stop)
					if err == nil || err == errSentThenFailed {
						call.Sent("https://example.com", "送信")
					}
					if err == errNothingToSend {
						err = nil // チェックがもう付いていた browser.check のように、送らずに終えた
					}
					return "ok", err
				}}
			ask := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ask"},
				Run: func(ctx context.Context, call *engine.Call, args map[string]any) (any, error) {
					call.RunScenario(ctx, sub, catalog(op))
					stop() // LLM の次の答えを待つ間にアプリを終えた
					return nil, ctx.Err()
				}}
			m, j := newMachine(t, s, catalog(ask))
			if out := m.Run(ctx); out.Status != engine.Canceled {
				t.Fatalf("%+v", out)
			}
			if p := j.Restore(t).Pending; p != c.pending {
				t.Fatalf("送信の途中: %q", p)
			}
		})
	}
}

// flakySave は、送信の途中を外す保存を一度だけ失敗する Journal。
type flakySave struct {
	*testutil.Journal
	seen, failed bool
}

func (j *flakySave) Save(st *engine.State) error {
	if st.Pending != "" {
		j.seen = true
	} else if j.seen && !j.failed {
		j.failed = true
		return errors.New("disk busy")
	}
	return j.Journal.Save(st)
}

// ツールのシナリオが何も送らずに終えたことを保存できなくても、呼んだステップが失敗したら保存し直し、
// 成功したら次のステップの前に保存する。
func TestUnsavedPendingIsSavedLater(t *testing.T) {
	failing := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			return nil, errors.New("要素が見つかりません")
		}}
	sub := parse(t, `{"steps": [{"id": "x", "op": "test.send"}]}`)
	for _, askErr := range []error{errors.New("LLM が答えませんでした"), nil} {
		ask := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ask"},
			Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
				c.RunScenario(ctx, sub, catalog(failing))
				return "answer", askErr
			}}
		// 次のステップで失敗させて、終わりの保存がない状態にする。
		s := parse(t, `{"steps": [{"id": "ask", "op": "test.ask", "as": "a"}, {"id": "f", "fail": "\"止める\""}]}`)
		m, j := newMachine(t, s, catalog(ask))
		fj := &flakySave{Journal: j}
		m.Journal = fj
		if out := m.Run(context.Background()); out.Status != engine.Failed {
			t.Fatalf("%+v", out)
		}
		if !fj.failed {
			t.Fatal("保存の失敗を起こせていません")
		}
		if p := j.Restore(t).Pending; p != "" {
			t.Fatalf("%v: 何も送っていないのに送信の途中のままです: %q", askErr, p)
		}
	}
}

var (
	errSentThenFailed = errors.New("送ったあとで失敗しました")
	errNothingToSend  = errors.New("送るものがありませんでした")
)

// brokenLog は、記録(Log)だけが書けない Journal。
type brokenLog struct{ *testutil.Journal }

func (brokenLog) Log(engine.Event) error { return errors.New("disk full") }

// 送ったものの記録を残せなければ、そのステップの失敗にして止める。再開しても二重に送らない。
func TestRunFailsWhenTheRecordCannotBeSaved(t *testing.T) {
	calls := 0
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send"}, {"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog(send))
	m.Journal = brokenLog{j}
	out := m.Run(context.Background())
	if out.Status != engine.Failed || out.Step != "s" || out.Error != "実行の記録を保存できません: disk full" {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || calls != 1 {
		t.Fatalf("再開で二重に送りました: calls=%d %+v", calls, out)
	}
}

// 待つことを記録できなければ失敗にし、再開したときは待ち直す(待たずに次のステップへ進まない)。
func TestWaitIsKeptWhenItCannotBeRecorded(t *testing.T) {
	s := parse(t, `{"steps": [
		{"id": "w", "op": "time.sleep", "args": {"seconds": 3600}},
		{"id": "b", "set": {"n": "1"}}
	]}`)
	m, j := newMachine(t, s, catalog())
	m.Journal = brokenLog{j}
	if out := m.Run(context.Background()); out.Status != engine.Failed || out.Step != "w" {
		t.Fatalf("%+v", out)
	}
	if pos := j.Restore(t).Position(); pos != "w" {
		t.Fatalf("待たずに %q から続けます", pos)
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

// 送ってから失敗したものも、上限の回数に数える。
func TestLimitCountsSendsThatFailed(t *testing.T) {
	calls := 0
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Sent("https://example.com", "送信")
			return nil, errors.New("返事がありません")
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send", "limit": {"max": 1, "per": "day"}}]}`)
	m, j := newMachine(t, s, catalog(send))
	m.Run(context.Background())
	// 同じタスクの次の実行。
	m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: engine.NewState(s, nil), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Failed || !strings.Contains(out.Error, "上限") || calls != 1 {
		t.Fatalf("calls=%d %+v", calls, out)
	}
}

// 問い合わせで外へ渡してから失敗したもの(LLM が答えを返さなかったなど)も、上限の回数に数える。
func TestLimitCountsQueriesThatFailed(t *testing.T) {
	calls := 0
	ask := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ask"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Shared("llm:x", "LLM に渡しました")
			return nil, errors.New("500 Internal Server Error")
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.ask", "limit": {"max": 1, "per": "day"}}]}`)
	m, j := newMachine(t, s, catalog(ask))
	m.Run(context.Background())
	m2 := &engine.Machine{Scenario: s, Ops: catalog(ask), State: engine.NewState(s, nil), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Failed || !strings.Contains(out.Error, "上限") || calls != 1 {
		t.Fatalf("calls=%d %+v", calls, out)
	}
}

// subLogBroken は、LLM のツールとして実行するシナリオの記録だけが書けない Journal。
type subLogBroken struct{ *testutil.Journal }

func (j subLogBroken) Log(e engine.Event) error {
	if strings.Contains(e.Step, ">") {
		return errors.New("disk full")
	}
	return j.Journal.Log(e)
}

// LLM のツールとして実行したシナリオの記録を残せなければ、それを呼んだステップも失敗にし、次のツールも実行しない。
func TestToolScenarioRecordFailureStopsTheCaller(t *testing.T) {
	var again engine.Outcome
	sub := parse(t, `{"steps": [{"id": "x", "op": "store.set", "args": {"key": "k", "value": 1}}]}`)
	tool := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.tool"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			// LLM はツールの失敗を受け取っても、ツールを呼び直したり答えを返したりすることがある。
			c.RunScenario(ctx, sub, catalog())
			again = c.RunScenario(ctx, sub, catalog())
			return "答え", nil
		}}
	s := parse(t, `{"steps": [{"id": "ask", "op": "test.tool"}, {"id": "next", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog(tool))
	m.Journal = subLogBroken{j}
	out := m.Run(context.Background())
	if out.Status != engine.Failed || out.Step != "ask" || !strings.Contains(out.Error, "記録を保存できません") {
		t.Fatalf("%+v", out)
	}
	if again.Status != engine.Failed || !strings.Contains(again.Error, "記録を保存できない") {
		t.Fatalf("記録を残せないまま、次のツールを実行しました: %+v", again)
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

// 繰り返しの中で止まったとき、その回のまだ実行していないステップを続きの位置より前に移したら、その回で飛ばすので断る。
func TestRebaseRefusesToSkipStepsInTheCurrentLoopItem(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}},
			{"id": "bad", "set": {"n": "1"}},
			{"id": "q", "op": "store.set", "args": {"key": "q", "value": 1}}
		]}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: ""},
		{Block: "l/do", Next: "bad", Loop: &engine.Loop{Step: "l", Items: []any{1.0, 2.0}, Pos: 0}}}
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	fixed := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "q", "op": "store.set", "args": {"key": "q", "value": 1}},
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}}
		]}
	]}`)
	if err := j.Restore(t).Rebase(prev, fixed); err == nil || !strings.Contains(err.Error(), "飛ばします") {
		t.Fatalf("その回で q を飛ばします: %v", err)
	}
}

func TestRebaseRefusesToMoveDoneStepsIntoTheCurrentLoop(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "a", "op": "store.set", "args": {"key": "a", "value": 1}},
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}},
			{"id": "bad", "set": {"n": "1"}}
		]}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: ""},
		{Block: "l/do", Next: "bad", Loop: &engine.Loop{Step: "l", Items: []any{1.0, 2.0}, Pos: 0}}}
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	fixed := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "a", "op": "store.set", "args": {"key": "a", "value": 1}},
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}},
			{"id": "bad", "set": {"n": "1"}}
		]}
	]}`)
	if err := j.Restore(t).Rebase(prev, fixed); err == nil || !strings.Contains(err.Error(), "次の回で二重に") {
		t.Fatalf("次の回で a を二重に実行します: %v", err)
	}
	// 最後の回なら、次の回はないので続けられる。
	st := j.Restore(t)
	st.Frames[0].Cursors[1].Loop.Pos = 1
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
}

func TestRebaseRefusesToChangeTheKindOfTheCurrentLoop(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "l", "for": "x", "in": "[1, 2]", "do": [
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}},
			{"id": "bad", "set": {"n": "1"}}
		]}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: ""},
		{Block: "l/do", Next: "bad", Loop: &engine.Loop{Step: "l", Items: []any{1.0, 2.0}, Pos: 1}}}
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	fixed := parse(t, `{"steps": [
		{"id": "l", "while": "true", "do": [
			{"id": "p", "op": "store.set", "args": {"key": "p", "value": 1}},
			{"id": "bad", "set": {"n": "1"}}
		]}
	]}`)
	if err := j.Restore(t).Rebase(prev, fixed); err == nil || !strings.Contains(err.Error(), "同じ種類の繰り返し") {
		t.Fatalf("for を while に変えたのに続けます: %v", err)
	}
}

type closeCounter struct{ n *int }

func (c closeCounter) Close() error { *c.n++; return nil }

// 壊れて閉じたものを開き直しても、終わるときに一度だけ閉じる。
func TestReopenedResourceIsClosedOnce(t *testing.T) {
	env := &engine.Env{}
	var first, second int
	if _, err := env.Resource("k", func() (io.Closer, error) { return closeCounter{&first}, nil }); err != nil {
		t.Fatal(err)
	}
	if err := env.DropResource("k"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Resource("k", func() (io.Closer, error) { return closeCounter{&second}, nil }); err != nil {
		t.Fatal(err)
	}
	if err := env.Close(); err != nil {
		t.Fatal(err)
	}
	if first != 1 || second != 1 {
		t.Fatalf("閉じた回数: %d, %d", first, second)
	}
}

// 送ったステップを終えたことは、結果を変数に入れて先へ進めてから残す(すぐ落ちても、結果のあるステップを
// 送ったか分からないものとして止めない)。
func TestFinishedSendIsSavedWithResult(t *testing.T) {
	calls := 0
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	s := parse(t, `{"steps": [{"id": "s", "op": "test.send", "as": "r"}, {"id": "t", "set": {"n": "$r"}}], "output": "$n"}`)
	m, j := newMachine(t, s, catalog(send))
	m.Journal = &crashAfterOp{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(send), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || out.Output != "ok" || calls != 1 {
		t.Fatalf("calls=%d %+v", calls, out)
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// crashAfterOp は、上限の回数に数える記録のあとで状態を一度だけ保存でき、そのあとは保存できない(落ちたのと同じ)Journal。
type crashAfterOp struct {
	*testutil.Journal
	logged, saved bool
}

func (j *crashAfterOp) Log(e engine.Event) error {
	j.logged = j.logged || e.Kind == engine.EventOp
	return j.Journal.Log(e)
}

func (j *crashAfterOp) Save(st *engine.State) error {
	if j.saved {
		return errors.New("落ちました")
	}
	j.saved = j.logged
	return j.Journal.Save(st)
}

// 送らない操作も、上限の回数に数える記録を残せなければ、再開で数える。
func TestUncountedQueryIsCountedOnResume(t *testing.T) {
	query := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.query"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) { return "ok", nil }}
	s := parse(t, `{"steps": [{"id": "q", "op": "test.query", "limit": {"max": 5, "per": "day"}}]}`)
	m, j := newMachine(t, s, catalog(query))
	m.Journal = &opLogFailsOnce{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(query), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("q", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// 数えられなかったステップを直したシナリオで消しても、再開で数える。
func TestUncountedRemovedStepIsCounted(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog())
	m.State.Uncounted = []engine.Uncounted{{Step: "s", Op: "test.send"}}
	if out := m.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// LLM のツールのシナリオで送ったステップも、上限の回数に数える記録を残せなければ、再開で数える。
func TestUncountedToolSendIsCountedOnResume(t *testing.T) {
	calls := 0
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			calls++
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	tool := parse(t, `{"steps": [{"id": "n", "op": "test.send"}]}`)
	ai := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ai"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			if out := c.RunScenario(ctx, tool, catalog(send)); out.Status != engine.Succeeded {
				return nil, errors.New(out.Error)
			}
			return "done", nil
		}}
	s := parse(t, `{"steps": [{"id": "a", "op": "test.ai"}]}`)
	m, j := newMachine(t, s, catalog(ai))
	m.Journal = &opLogFailsOnce{Journal: j}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(ai), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded || calls != 1 {
		t.Fatalf("calls=%d %+v", calls, out)
	}
	if n, _ := j.CountSince("a>n", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// logFailsFor は、ステップ step の記録だけを一度書けない Journal。
type logFailsFor struct {
	*testutil.Journal
	step   string
	failed bool
}

func (j *logFailsFor) Log(e engine.Event) error {
	if e.Step == j.step && !j.failed {
		j.failed = true
		return errors.New("disk full")
	}
	return j.Journal.Log(e)
}

// 数えられなかったものを再開で数える途中で記録を残せなくなっても、数えた分は次の再開で数え直さない。
func TestUncountedArePartlyCounted(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, s, catalog())
	m.State.Uncounted = []engine.Uncounted{{Step: "a", Op: "test.send"}, {Step: "b", Op: "test.send"}}
	m.Journal = &logFailsFor{Journal: j, step: "b"}
	if out := m.Run(context.Background()); out.Status != engine.Failed {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	for _, id := range []string{"a", "b"} {
		if n, _ := j.CountSince(id, time.Time{}); n != 1 {
			t.Fatalf("%s を上限の回数に %d 回数えました", id, n)
		}
	}
}

// 送信の途中で止まったステップを、直したシナリオで列ごと消しても、上限の回数に数える。
func TestUncertainSendInRemovedBlockIsCounted(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "c", "if": "true", "then": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}}], "else": [{"id": "e", "set": {"n": "1"}}]},
		{"id": "t", "set": {"n": "2"}}
	]}`)
	fixed := parse(t, `{"steps": [
		{"id": "c", "set": {"n": "1"}},
		{"id": "t", "set": {"n": "2"}}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef, Next: "t"}, {Block: "c/then", Next: "s"}}
	m.State.Pending = "s"
	st := m.State
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("s", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// 送信の途中で止まったステップの操作を直したシナリオで変えても、上限の回数には直す前の操作として数える。
func TestUncertainSendIsCountedAsPreviousOp(t *testing.T) {
	prev := parse(t, `{"steps": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}}, {"id": "t", "set": {"n": "1"}}]}`)
	fixed := parse(t, `{"steps": [{"id": "s", "op": "store.get", "args": {"key": "k"}}, {"id": "t", "set": {"n": "1"}}]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Pending = "s"
	st := m.State
	if err := st.Rebase(prev, fixed); err != nil {
		t.Fatal(err)
	}
	m2 := &engine.Machine{Scenario: fixed, Ops: catalog(), State: st, Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	var ops []string
	for _, e := range j.Events {
		if e.Kind == engine.EventOp {
			ops = append(ops, e.Step+":"+e.Message)
		}
	}
	if !slices.Equal(ops, []string{"s:store.set"}) {
		t.Fatalf("%v", ops)
	}
}

// 結果のない送信の途中で先へ進めなくても、数えていないものと送信の途中のステップは数える。
func TestUncountedAreCountedEvenIfResumeStops(t *testing.T) {
	s := parse(t, `{"steps": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}, "as": "r"}]}`)
	m, j := newMachine(t, s, catalog())
	m.State.Pending = "s"
	m.State.Uncounted = []engine.Uncounted{{Step: "a", Op: "test.send"}}
	if out := m.Run(context.Background()); out.Status != engine.Failed || !strings.Contains(out.Error, "結果 r がありません") {
		t.Fatalf("%+v", out)
	}
	m2 := &engine.Machine{Scenario: s, Ops: catalog(), State: j.Restore(t), Journal: j, Env: m.Env}
	m2.Run(context.Background())
	for _, id := range []string{"a", "s"} {
		if n, _ := j.CountSince(id, time.Time{}); n != 1 {
			t.Fatalf("%s を上限の回数に %d 回数えました", id, n)
		}
	}
}

// 送ってから待つステップは、待ちに入れば(待つことを記録できなくても)送信の途中ではなく次へ進み、再開で二度送らない。
func TestSendThenWait(t *testing.T) {
	for _, failLog := range []bool{false, true} {
		calls := 0
		op := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.sendwait"}, Sends: true,
			Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
				calls++
				c.Sent("https://example.com", "送信")
				return nil, &engine.ErrWait{Until: time.Now()}
			}}
		s := parse(t, `{"steps": [{"id": "s", "op": "test.sendwait"}, {"id": "t", "set": {"n": "1"}}]}`)
		m, j := newMachine(t, s, catalog(op))
		want := engine.Waiting
		if failLog {
			m.Journal = &logFailsFor{Journal: j, step: "s"}
			want = engine.Failed
		}
		if out := m.Run(context.Background()); out.Status != want {
			t.Fatalf("%v: %+v", failLog, out)
		}
		st := j.Restore(t)
		if st.Pending != "" || st.Position() != "t" {
			t.Fatalf("%v: 待ちに入ったのに送信の途中のままです: %+v", failLog, st)
		}
		m2 := &engine.Machine{Scenario: s, Ops: catalog(op), State: st, Journal: j, Env: m.Env}
		if out := m2.Run(context.Background()); out.Status != engine.Succeeded || calls != 1 {
			t.Fatalf("%v: calls=%d %+v", failLog, calls, out)
		}
	}
}

// LLM のツールのシナリオの中で送っている途中に落ちても、再開でそのツールのステップを上限の回数に数える。
func TestToolSendCutOffIsCounted(t *testing.T) {
	j := &crashJournal{Journal: &testutil.Journal{}}
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			j.down = true // 送っている途中で落ちる
			return nil, errors.New("落ちました")
		}}
	tool := parse(t, `{"steps": [{"id": "n", "op": "test.send"}]}`)
	ai := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ai"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			c.RunScenario(ctx, tool, catalog(send))
			return nil, errors.New("落ちました")
		}}
	s := parse(t, `{"steps": [{"id": "a", "op": "test.ai"}, {"id": "t", "set": {"n": "1"}}]}`)
	m, _ := newMachine(t, s, catalog(ai))
	m.Journal = j
	m.Run(context.Background())
	j.down = false
	m2 := &engine.Machine{Scenario: s, Ops: catalog(ai), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("a>n", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// crashJournal は、down の間は状態を保存できない(アプリが落ちたのと同じ)Journal。
type crashJournal struct {
	*testutil.Journal
	down bool
}

func (j *crashJournal) Save(st *engine.State) error {
	if j.down {
		return errors.New("落ちました")
	}
	return j.Journal.Save(st)
}

// LLM のツールのシナリオの中で送ったステップの記録を残せず、そのまま落ちても、再開で一度だけ数える。
func TestUncountedToolSendThenCrashIsCountedOnce(t *testing.T) {
	j := &crashJournal{Journal: &testutil.Journal{}}
	send := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.send"}, Sends: true,
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			c.Sent("https://example.com", "送信")
			return "ok", nil
		}}
	tool := parse(t, `{"steps": [{"id": "n", "op": "test.send"}]}`)
	ai := &engine.Op{OpSpec: &scenario.OpSpec{Name: "test.ai"},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			c.RunScenario(ctx, tool, catalog(send))
			return nil, errors.New("落ちました")
		}}
	s := parse(t, `{"steps": [{"id": "a", "op": "test.ai"}, {"id": "t", "set": {"n": "1"}}]}`)
	m, _ := newMachine(t, s, catalog(ai))
	// a>n の記録を残せず、それを残した直後に落ちる。
	m.Journal = &downAfterSave{crashJournal: j, opLogFailsOnce: &opLogFailsOnce{Journal: j.Journal}}
	m.Run(context.Background())
	j.down = false
	m2 := &engine.Machine{Scenario: s, Ops: catalog(ai), State: j.Restore(t), Journal: j, Env: m.Env}
	if out := m2.Run(context.Background()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	if n, _ := j.CountSince("a>n", time.Time{}); n != 1 {
		t.Fatalf("上限の回数に %d 回数えました", n)
	}
}

// downAfterSave は、記録を一度書けなかったあと、状態を一度だけ保存してから落ちる Journal。
type downAfterSave struct {
	*crashJournal
	*opLogFailsOnce
}

func (j *downAfterSave) Log(e engine.Event) error { return j.opLogFailsOnce.Log(e) }

func (j *downAfterSave) Save(st *engine.State) error {
	err := j.crashJournal.Save(st)
	if j.opLogFailsOnce.failed {
		j.down = true
	}
	return err
}

func (j *downAfterSave) CountSince(step string, since time.Time) (int, error) {
	return j.crashJournal.CountSince(step, since)
}

// 止まった繰り返しを直したシナリオで関数へ移したら(関数から出したときも)、別の変数とフレームで続けないよう再開を断る。
func TestRebaseRefusesBlockMovedToAnotherFunction(t *testing.T) {
	prev := parse(t, `{"steps": [
		{"id": "p", "set": {"n": "1"}},
		{"id": "l", "for": "i", "in": "[1, 2]", "do": [
			{"id": "a", "set": {"x": "$i"}},
			{"id": "b", "set": {"y": "$i"}}
		]}
	]}`)
	m, j := newMachine(t, prev, catalog())
	m.State.Frames[0].Cursors = []*engine.Cursor{{Block: scenario.MainRef}, {Block: "l/do", Next: "b", Loop: &engine.Loop{Step: "l", Items: []any{1.0, 2.0}}}}
	if err := j.Save(m.State); err != nil {
		t.Fatal(err)
	}
	moved := parse(t, `{"steps": [{"id": "p", "set": {"n": "1"}}], "functions": {"f": {"params": ["n"], "steps": [
		{"id": "l", "for": "i", "in": "[1, 2]", "do": [
			{"id": "a", "set": {"x": "$i"}},
			{"id": "b", "set": {"y": "$n"}}
		]}
	]}}}`)
	if err := j.Restore(t).Rebase(prev, moved); err == nil || !strings.Contains(err.Error(), "別の関数") {
		t.Fatalf("関数へ移した繰り返しの中から続けます: %v", err)
	}
}

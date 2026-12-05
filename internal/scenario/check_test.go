package scenario_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/ai"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/ops/pdf"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

var cat = engine.Catalog{}.Add(core.Ops()...).Add(browser.Ops()...).Add(pdf.Ops()...).Add(ai.Ops()...)

func check(t *testing.T, src string) *scenario.Report {
	t.Helper()
	return scenario.Check(testutil.Parse(t, src), cat, scenario.CheckOptions{})
}

func sendsFor(r *scenario.Report, dest string) []string {
	var srcs []string
	for _, s := range r.Sends {
		if s.Dest == dest {
			for _, d := range s.Data {
				srcs = append(srcs, d.Sources...)
			}
		}
	}
	return srcs
}

// 最初の実用シナリオの形で、送り先と送るデータの出どころが洗い出せること。
func TestFirstScenarioFlows(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "https://site.example/login"}},
		{"id": "pw", "op": "browser.type", "args": {"selector": "#pw", "secret": {"origin": "https://site.example", "name": "password"}}},
		{"id": "login", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "tpl", "op": "artifact.read", "args": {"name": "template.txt"}, "as": "template"},
		{"id": "links", "op": "browser.links", "args": {"selector": "a.item"}, "as": "urls"},
		{"id": "init", "set": {"sent": "0"}},
		{"id": "each", "for": "u", "in": "$urls", "do": [
			{"id": "enough", "if": "$sent >= 10", "then": [{"id": "stop", "break": true}]},
			{"id": "detail", "op": "browser.open", "args": {"origins": ["https://site.example"]}, "with": {"url": "$u"}},
			{"id": "dl", "op": "browser.download", "args": {"selector": "a.pdf"}, "as": "file"},
			{"id": "text", "op": "pdf.text", "with": {"path": "$file"}, "as": "pages"},
			{"id": "judge", "op": "llm.chat", "args": {"model": "openai/gpt", "schema": {"type": "object", "properties": {"ok": {"type": "boolean"}}, "required": ["ok"]}},
				"with": {"prompt": "$pages | join(\"\\n\")"}, "as": "j"},
			{"id": "match", "if": "$j.ok", "then": [
				{"id": "write", "op": "llm.chat", "args": {"model": "openai/gpt"}, "with": {"prompt": "$template + ($pages | join(\"\\n\"))"}, "as": "body"},
				{"id": "fill", "op": "browser.type", "args": {"selector": "textarea"}, "with": {"text": "$body"}},
				{"id": "send", "op": "browser.click", "args": {"selector": "#submit"}, "limit": {"max": 10, "per": "day"}},
				{"id": "count", "set": {"sent": "$sent + 1"}}
			]}
		]}
	], "output": "$sent"}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !reflect.DeepEqual(dests(r), []string{"https://site.example", "llm:openai"}) {
		t.Fatalf("送り先: %v", dests(r))
	}
	toLLM := sendsFor(r, "llm:openai")
	for _, want := range []string{"https://site.example", "artifact"} {
		if !contains(toLLM, want) {
			t.Fatalf("LLM へ送るデータの出どころに %s がありません: %v", want, toLLM)
		}
	}
	toSite := sendsFor(r, "https://site.example")
	if !contains(toSite, "llm:openai") || !contains(toSite, "secret:https://site.example password") {
		t.Fatalf("サイトへ送るデータの出どころ: %v", toSite)
	}
	if r.Output.String() != "number" {
		t.Fatalf("出力の型: %v", r.Output)
	}
	if len(r.Limits) != 1 || r.Limits[0].Max != 10 {
		t.Fatalf("上限: %+v", r.Limits)
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// 条件分岐を通して間接的に影響するデータも、送るデータの出どころに含めること。
func TestIndirectFlowThroughCondition(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "v", "op": "store.get", "args": {"key": "flag"}, "as": "flag"},
		{"id": "open", "op": "browser.open", "args": {"url": "https://a.example/"}},
		{"id": "c", "if": "$flag == true", "then": [
			{"id": "t", "op": "browser.type", "args": {"selector": "#x", "text": "yes"}}
		]}
	]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "https://a.example"), "store") {
		t.Fatalf("%+v", r.Sends)
	}
}

func TestFunctionsCarrySources(t *testing.T) {
	r := check(t, `{
		"functions": {"wrap": {"params": ["s"], "steps": [{"id": "r", "return": "\"<\" + $s + \">\""}]}},
		"steps": [
			{"id": "a", "op": "artifact.read", "args": {"name": "x"}, "as": "x"},
			{"id": "w", "call": "wrap", "with": {"s": "$x"}, "as": "y"},
			{"id": "s", "op": "store.set", "args": {"key": "k"}, "with": {"value": "$y"}}
		], "output": "$y"}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "store"), "artifact") || r.Output.String() != "string" {
		t.Fatalf("%+v %v", r.Sends, r.Output)
	}
}

func TestStructuralErrors(t *testing.T) {
	cases := map[string]string{
		`{"steps": [{"id": "a", "set": {"x": "1"}}, {"id": "a", "set": {"y": "1"}}]}`:                       "重複",
		`{"steps": [{"set": {"x": "1"}}]}`:                                                                  "id",
		`{"steps": [{"id": "a", "set": {"x": "1"}, "op": "file.read"}]}`:                                    "1 つだけ",
		`{"steps": [{"id": "a", "break": true}]}`:                                                           "break",
		`{"steps": [{"id": "a", "op": "nope"}]}`:                                                            "nope",
		`{"steps": [{"id": "a", "op": "file.read"}]}`:                                                       "path",
		`{"steps": [{"id": "a", "set": {"x": "$undefined"}}]}`:                                              "undefined",
		`{"steps": [{"id": "a", "op": "browser.click", "args": {"selector": "#x"}}]}`:                       "browser.open",
		`{"steps": [{"id": "a", "op": "llm.chat", "args": {"prompt": "x"}, "with": {"model": "\"a/b\""}}]}`: "args に固定",
		`{"steps": [{"id": "a", "for": "x", "in": "\"str\"", "do": []}]}`:                                   "配列",
	}
	for src, want := range cases {
		r := check(t, src)
		if r.OK() || !strings.Contains(r.Err().Error(), want) {
			t.Errorf("%s: %q を含む誤りを期待しましたが %v", src, want, r.Err())
		}
	}
}

func TestSignatureIgnoresStepIDsButNotFlows(t *testing.T) {
	a := check(t, `{"steps": [{"id": "a", "op": "store.set", "args": {"key": "k", "value": 1}}]}`)
	b := check(t, `{"steps": [{"id": "b", "op": "store.set", "args": {"key": "k2", "value": 2}}]}`)
	c := check(t, `{"steps": [{"id": "x", "op": "artifact.read", "args": {"name": "n"}, "as": "v"}, {"id": "b", "op": "store.set", "args": {"key": "k"}, "with": {"value": "$v"}}]}`)
	if a.Signature() != b.Signature() {
		t.Fatal("値だけの違いで承認が要ることになっています")
	}
	if a.Signature() == c.Signature() {
		t.Fatal("送るデータの出どころが変わったのに同じとみなしています")
	}
}

func TestInferTypes(t *testing.T) {
	cases := map[string]string{
		`{name: "a", n: 1}`:           `{n: number, name: string}`,
		`[1, 2] | map(. * 2)`:         `number[]`,
		`"x" | length`:                `number`,
		`if true then 1 else "a" end`: `number | string`,
		`{a: 1} | .a`:                 `number`,
		`[{a: 1}, {a: "x"}] | .[0].a`: `null | number | string`,
		`"a,b" | split(",")`:          `string[]`,
		`getpath(["a"])`:              `不定`,
	}
	for src, want := range cases {
		e, err := scenario.CompileExpr(src, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.Infer(nil).String(); got != want {
			t.Errorf("%s: %s を期待しましたが %s", src, want, got)
		}
	}
}

func dests(r *scenario.Report) []string {
	var ds []string
	for _, s := range r.Sends {
		ds = append(ds, s.Dest)
	}
	return ds
}

// 引数をそのまま返す操作では、返した値の出どころに引数の出どころが残ること。
func TestPathOutputsKeepArgSources(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "k", "op": "store.get", "args": {"key": "name"}, "as": "name"},
		{"id": "w", "op": "file.write", "args": {"content": "x"}, "with": {"path": "$name"}, "as": "p1"},
		{"id": "r", "op": "artifact.read", "args": {"name": "a"}, "with": {"path": "$name"}, "as": "p2"},
		{"id": "i", "op": "pdf.images", "with": {"path": "$name"}, "as": "p3"},
		{"id": "s", "op": "artifact.save", "args": {"name": "out"}, "with": {"content": "[$p1, $p2, $p3] | tostring"}}
	]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "artifact"), "store") {
		t.Fatalf("%+v", r.Sends)
	}
}

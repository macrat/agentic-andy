package scenario_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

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
	if !reflect.DeepEqual(testutil.Dests(r), []string{"https://site.example", "llm:openai"}) {
		t.Fatalf("送り先: %v", testutil.Dests(r))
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

// 再帰する関数でも、再帰呼び出しに渡した引数の出どころと、戻り値の型が求まること。
func TestRecursiveFunctions(t *testing.T) {
	r := check(t, `{
		"functions": {
			"pass": {"params": ["s", "n"], "steps": [
				{"id": "c", "if": "$n > 0", "then": [
					{"id": "a", "op": "artifact.read", "args": {"name": "x"}, "as": "x"},
					{"id": "p", "call": "pass", "with": {"s": "$x", "n": "$n - 1"}}
				], "else": [
					{"id": "w", "op": "store.set", "args": {"key": "k"}, "with": {"value": "$s"}}
				]}
			]},
			"count": {"params": ["n"], "steps": [
				{"id": "z", "if": "$n <= 0", "then": [{"id": "r0", "return": "0"}]},
				{"id": "m", "call": "count", "with": {"n": "$n - 1"}, "as": "m"},
				{"id": "r1", "return": "$m + 1"}
			]}
		},
		"steps": [
			{"id": "go", "call": "pass", "with": {"s": "\"x\"", "n": "2"}},
			{"id": "k", "call": "count", "with": {"n": "3"}, "as": "k"}
		], "output": "$k"}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "store"), "artifact") || r.Output.String() != "number" {
		t.Fatalf("%+v %v", r.Sends, r.Output)
	}
}

// 再帰した呼び出しの奥で書いたファイルを、呼び出しのあとで読んで送るときも、ファイルの出どころがわかること。
func TestRecursionCarriesFiles(t *testing.T) {
	r := check(t, `{
		"functions": {"f": {"params": ["n"], "steps": [
			{"id": "c", "if": "$n > 0", "then": [
				{"id": "rec", "call": "f", "with": {"n": "$n - 1"}},
				{"id": "rd", "op": "file.read", "args": {"path": "a.txt"}, "as": "x"},
				{"id": "send", "op": "store.set", "args": {"key": "k"}, "with": {"value": "$x"}}
			], "else": [
				{"id": "ar", "op": "artifact.read", "args": {"name": "secret"}, "as": "s"},
				{"id": "wr", "op": "file.write", "args": {"path": "a.txt"}, "with": {"content": "$s"}}
			]}
		]}},
		"steps": [{"id": "go", "call": "f", "with": {"n": "2"}}]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "store"), "artifact") {
		t.Fatalf("%+v", r.Sends)
	}
}

// 繰り返しの中で型が広がる変数は、広がったあとの型で確かめる(最初の型では値を返さない式でもエラーにしない)。
func TestLoopWidensBeforeNeverErrors(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "a", "set": {"last": "false"}},
		{"id": "l", "for": "item", "in": "[{\"title\": \"a\"}, {\"title\": \"b\"}]", "do": [
			{"id": "c", "if": "$last != false", "then": [{"id": "s", "set": {"n": "$last.title"}}]},
			{"id": "u", "set": {"last": "$item"}}
		]}
	]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
}

// 再帰しない関数の呼び出しが深くても、静的チェックはすぐ終わる。
func TestNestedCallsAreCheckedOnce(t *testing.T) {
	const depth = 30
	fns := []string{}
	for i := range depth {
		body := fmt.Sprintf(`{"id": "r%d", "return": "$n + 1"}`, i)
		if i < depth-1 {
			body = fmt.Sprintf(`{"id": "c%d", "call": "f%d", "with": {"n": "$n"}, "as": "m"}, {"id": "r%d", "return": "$m"}`, i, i+1, i)
		}
		fns = append(fns, fmt.Sprintf(`"f%d": {"params": ["n"], "steps": [%s]}`, i, body))
	}
	start := time.Now()
	r := check(t, `{"functions": {`+strings.Join(fns, ",")+`}, "steps": [{"id": "go", "call": "f0", "with": {"n": "1"}}]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("%v かかりました", d)
	}
}

// 変数をキーにしたオブジェクト({$k: v})も、その変数のデータを送るものとして数える。
func TestVariableKeyCarriesSources(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "ar", "op": "artifact.read", "args": {"name": "secret"}, "as": "k"},
		{"id": "send", "op": "store.set", "args": {"key": "x"}, "with": {"value": "{$k: 1}"}}
	]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !contains(sendsFor(r, "store"), "artifact") {
		t.Fatalf("%+v", r.Sends)
	}
	// 分解して束ねる形のキーに使った変数も、送るデータに影響する。
	for _, expr := range []string{`{a: 1} | . as {($k): $v} | $v`, `reduce ({a: 1}) as {($k): $v} (0; . + $v)`} {
		b, _ := json.Marshal(expr)
		r := check(t, `{"steps": [
			{"id": "ar", "op": "artifact.read", "args": {"name": "secret"}, "as": "k"},
			{"id": "send", "op": "store.set", "args": {"key": "x"}, "with": {"value": `+string(b)+`}}
		]}`)
		if !contains(sendsFor(r, "store"), "artifact") {
			t.Errorf("%s: %+v %v", expr, r.Sends, r.Err())
		}
	}
}

func TestStructuralErrors(t *testing.T) {
	cases := map[string]string{
		`{"steps": [{"id": "a", "set": {"x": "1"}}, {"id": "a", "set": {"y": "1"}}]}`:                                                             "重複",
		`{"steps": [{"set": {"x": "1"}}]}`:                                                                                                        "id",
		`{"steps": [{"id": "a", "set": {"x": "1"}, "op": "file.read"}]}`:                                                                          "1 つだけ",
		`{"steps": [{"id": "a", "break": true}]}`:                                                                                                 "break",
		`{"steps": [{"id": "a", "op": "nope"}]}`:                                                                                                  "nope",
		`{"steps": [{"id": "a", "op": "file.read"}]}`:                                                                                             "path",
		`{"steps": [{"id": "a", "set": {"x": "$undefined"}}]}`:                                                                                    "undefined",
		`{"steps": [{"id": "a", "op": "browser.click", "args": {"selector": "#x"}}]}`:                                                             "browser.open",
		`{"steps": [{"id": "a", "op": "llm.chat", "args": {"prompt": "x"}, "with": {"model": "\"a/b\""}}]}`:                                       "args に固定",
		`{"steps": [{"id": "a", "for": "x", "in": "\"str\"", "do": []}]}`:                                                                         "配列",
		`{"steps": [{"id": "a", "set": {"x": "\"s\""}}, {"id": "b", "op": "file.write", "args": {"content": "c"}, "with": {"path": "$x.name"}}]}`: "値を返しません",
		`{"steps": [{"id": "a", "set": {"n": "1"}}, {"id": "b", "for": "x", "in": "$n[]", "do": []}]}`:                                            "値を返しません",
		`{"steps": [{"id": "a", "set": {"x": "empty"}}]}`:                                                                                         "値を返しません",
		`{"steps": [{"id": "a", "set": {"x": "\"abc\" | reverse"}}]}`:                                                                             "値を返しません",
		`{"functions": {"f": {"steps": [{"id": "r", "return": "1 | error(\"x\")"}]}}, "steps": [{"id": "a", "call": "f", "as": "y"}]}`:            "値を返しません",
	}
	for src, want := range cases {
		r := check(t, src)
		if r.OK() || !strings.Contains(r.Err().Error(), want) {
			t.Errorf("%s: %q を含むエラーを期待しましたが %v", src, want, r.Err())
		}
	}
}

// 型で分けた分岐の中の式は、呼び出しによっては値を返さなくても、どれかの呼び出しで返せばエラーにしない。
func TestTypeGuardedBranchInFunction(t *testing.T) {
	r := check(t, `{"functions": {"label": {"params": ["v"], "steps": [
			{"id": "o", "if": "($v | type) == \"object\"", "then": [{"id": "r1", "return": "$v.name"}]},
			{"id": "r2", "return": "$v"}]}},
		"steps": [{"id": "a", "call": "label", "with": {"v": "\"plain\""}, "as": "x"},
			{"id": "b", "call": "label", "with": {"v": "{name: \"n\"}"}, "as": "y"}]}`)
	if !r.OK() {
		t.Fatal(r.Err())
	}
}

// いつも空の配列か null を繰り返す for の中は実行しないので、その中の値を返さない式や、繰り返す値の型をエラーにしない。
func TestIdleLoopBodyIsNotNever(t *testing.T) {
	for _, src := range []string{
		`{"steps": [{"id": "f", "for": "u", "in": "[]", "do": [{"id": "o", "op": "browser.open", "with": {"url": "$u"}, "args": {"origins": ["https://a.example"]}}]}]}`,
		`{"steps": [{"id": "f", "for": "x", "in": "[]", "do": [{"id": "s", "set": {"k": "$x | keys"}}]}]}`,
		`{"steps": [{"id": "a", "set": {"o": "{}"}}, {"id": "f", "for": "x", "in": "$o.items", "do": [{"id": "s", "set": {"k": "$x | to_entries"}}]}]}`,
	} {
		if r := check(t, src); !r.OK() {
			t.Errorf("%s: %v", src, r.Err())
		}
	}
	// 中を実行する繰り返しでは、今までどおりエラーにする。
	if r := check(t, `{"steps": [{"id": "f", "for": "x", "in": "[1]", "do": [{"id": "s", "set": {"k": "$x | keys"}}]}]}`); r.OK() {
		t.Error("値を返さない式をエラーにしません")
	}
}

// 繰り返しで型が固まるまで調べ直しても、同じ誤りを途中の型ごとに重ねて出さない。
func TestLoopReportsAnErrorOnce(t *testing.T) {
	r := check(t, `{"steps": [{"id": "a", "set": {"x": "1"}},
		{"id": "w", "while": "true", "do": [{"id": "f", "for": "y", "in": "$x", "do": []}, {"id": "s", "set": {"x": "\"s\""}}]}]}`)
	if len(r.Errors) != 1 || !strings.Contains(r.Errors[0].Message, "number | string") {
		t.Fatalf("%+v", r.Errors)
	}
}

// 型が固まらずに不定にした繰り返しでも、それまでに見つかった型のエラーと、値を返さない式を見逃さない。
func TestWidenedLoopKeepsErrors(t *testing.T) {
	r := check(t, `{"steps": [
		{"id": "a", "set": {"tree": "{}", "count": "0"}},
		{"id": "w", "while": "$count < 20", "do": [
			{"id": "g", "set": {"tree": "{child: $tree}", "count": "$count + 1"}},
			{"id": "o", "op": "browser.open", "args": {"url": "https://example.com"}},
			{"id": "t", "op": "browser.type", "args": {"selector": "#q"}, "with": {"text": "$count"}},
			{"id": "n", "set": {"x": "$count | error"}}
		]}
	]}`)
	msgs := fmt.Sprint(r.Errors)
	if !strings.Contains(msgs, "text") || !strings.Contains(msgs, "値を返しません") {
		t.Fatalf("%+v", r.Errors)
	}
}

func TestSyntaxErrorInLoop(t *testing.T) {
	// x の型が 2 巡目で変わるので、繰り返しを調べ直す。
	r := check(t, `{"steps": [{"id": "a", "set": {"x": "1"}},
		{"id": "w", "while": "true", "do": [{"id": "e", "set": {"y": "1 +"}}, {"id": "s", "set": {"x": "\"s\""}}]}]}`)
	if len(r.Errors) != 1 || r.Errors[0].Step != "e" {
		t.Fatalf("%+v", r.Errors)
	}
}

func TestSameSyntaxErrorInTwoSteps(t *testing.T) {
	r := check(t, `{"steps": [{"id": "e1", "set": {"y": "1 +"}}, {"id": "e2", "set": {"y": "1 +"}}]}`)
	if len(r.Errors) != 2 || r.Errors[0].Step != "e1" || r.Errors[1].Step != "e2" {
		t.Fatalf("%+v", r.Errors)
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

var inferEnv = map[string]any{
	"o":  map[string]any{"a": 1.0, "b": []any{"x", "y"}, "c": map[string]any{"d": true}},
	"xs": []any{map[string]any{"name": "p", "n": 1.0}, map[string]any{"name": "q", "n": 2.0}},
	"s":  "ab",
}

func inferTypes() map[string]*scenario.Type {
	env := map[string]*scenario.Type{}
	for k, v := range inferEnv {
		env[k] = scenario.TypeOf(v)
	}
	return env
}

// jq の式の型を、ユーザー定義の関数・パターン・reduce・foreach・代入・組み込み関数まで含めて推論できること。
func TestInferTypes(t *testing.T) {
	cases := map[string]string{
		`{name: "a", n: 1}`:             `{n: number, name: string}`,
		`[1, 2] | map(. * 2)`:           `number[]`,
		`if true then 1 else "a" end`:   `number | string`,
		`[{a: 1}, {a: "x"}] | .[0].a`:   `null | number | string`,
		`getpath(["a"])`:                `null`,
		`$o | getpath(["c", "d"])`:      `boolean`,
		`def f($x): $x + 1; f(2)`:       `number`,
		`def f(g): [g]; $o | f(.a, .b)`: `(number | string[])[]`,
		`def fac: if . <= 1 then 1 else . * (. - 1 | fac) end; 5 | fac`: `number`,
		`$o as {c: {d: $d}} | $d`:                   `boolean`,
		`$xs as [$first] | $first.name`:             `null | string`,
		`reduce $xs[] as $x (0; . + $x.n)`:          `number`,
		`[foreach $xs[] as $x (0; . + 1; $x.name)]`: `string[]`,
		`["a"] | .[0] |= ascii_downcase`:            `string[]`, `["a"] | last |= ascii_downcase`: `string[]`,
		`null | .[0] = 1`: `number[]`, `null | first = 1`: `number[]`, `null | .[2] = 1`: `(null | number)[]`,
		`$o | (null, [1]) | last = "x"`: `null | (number | string)[]`, `[] | del(last.a)`: `[]`, `null | del(last.a)`: `null`,
		`$o | .b[-1] = 1`: `{a: number, b: (number | string)[], c: {d: boolean}}`, `[1] | .[-1] |= tostring`: `(number | string)[]`,
		`$o | .a |= tostring`:                      `{a: string, b: string[], c: {d: boolean}}`,
		`$o | .c.d = 1`:                            `{a: number, b: string[], c: {d: number}}`,
		`$o | .z //= 3`:                            `{a: number, b: string[], c: {d: boolean}, z: number}`,
		`$o | del(.a)`:                             `{b: string[], c: {d: boolean}}`,
		`$o | .b[] |= length`:                      `{a: number, b: number[], c: {d: boolean}}`,
		`$o * {c: {e: 1}}`:                         `{a: number, b: string[], c: {d: boolean, e: number}}`,
		`$o | map_values(tostring)`:                `{a: string, b: string, c: string}`,
		`$o | with_entries(.value |= tostring)`:    `{[string]: string}`,
		`[{key: "a", v: 1}] | from_entries`:        `{[string]: null}`,
		`[{key: "a", Value: 1}] | from_entries`:    `{[string]: number}`,
		`$s as $k | {$k}`:                          `{k: string}`,
		`$o | {"$k"}`:                              `{"$k": null}`,
		`$xs | INDEX(.name)`:                       `{[string]: {n: number, name: string}}`,
		`[[1, [2]], ["a"]] | flatten`:              `(number | string)[]`,
		`$xs | flatten`:                            `{n: number, name: string}[]`,
		`$s as $k | {$k: 1}`:                       `{[string]: number}`,
		`1 as $k | {$k: 1}`:                        `never`,
		`{(1): 2}`:                                 `never`,
		`$s | capture("(?<y>a)(?<z>b)?")`:          `{y: null | string, z: null | string}`,
		`$s | [scan("a")]`:                         `string[]`,
		`[$s, 1, null] | .[] | values`:             `number | string`,
		`[$s, 1] | .[] | select(type == "number")`: `number`,
		`try error({code: 1}) catch .`:             `string | {code: number}`,
		`$s | gmtime`:                              `number[]`,
		`$s | fromjson`:                            `不定`,
	}
	for src, want := range cases {
		e, err := scenario.CompileExpr(src, []string{"o", "xs", "s"})
		if err != nil {
			t.Fatal(err)
		}
		if got := e.Infer(inferTypes()).String(); got != want {
			t.Errorf("%s: %s を期待しましたが %s", src, want, got)
		}
	}
}

// 推論した型が、実際に評価した値の型を必ず含むこと。
func TestInferredTypeContainsValue(t *testing.T) {
	for _, src := range []string{
		`$o | getpath([$s])`, `def r: [.[]? | r]; $o.b | r`, `$o as {a: $n, $b} | [$n, $b]`,
		`reduce $xs[] as {name: $k} ({}; .[$k] = 1)`, `[foreach $xs[] as $x (0; . + 1; [., $x.name])]`,
		`[$o | ..]`, `$o | .a = "x"`, `$o | .a += 1`, `$o | .b[0] = 1`, `$o + {z: 1}`, `$o[$s[0:1]]`,
		`$o | keys`, `$xs | from_entries`, `$o | to_entries`, `[[1, [2]], ["a"]] | flatten(1)`,
		`$s | match("a(?<x>b)")`, `$s | [scan("(a)")]`, `$o | [paths]`, `[1, 2] | add`, `[] | add`,
		`$xs | map(.n) | add`, `$xs | group_by(.name)`, `[[1], [2]] | transpose`, `[[1, 2], [3]] | [combinations]`,
		`$o | walk(if type == "number" then tostring else . end)`, `[$o | tostream]`, `[limit(2; $xs[])]`,
		`$xs | first`, `[range(3)]`, `$o.b | min`, `[label $f | 1, break $f]`, `try error("x") catch .`,
		`$s | .[1:]`, `$o | pick(.a)`, `$o | setpath(["c", "e"]; 1)`, `{($s): 1}`, `$s * 2`, `$s * 0`,
		`null | .[2] = 1`, `[] | .[3] = "x"`, `["a"] | .[0] |= ascii_downcase`, `["a"] | last |= ascii_downcase`, `$o | .. |= .`, `[2 | recurse(if . < 10 then . * 2 else empty end)]`,
		`$o | to_entries | from_entries`, `$xs | sort_by(.n) | reverse`, `$o | [.[]]`, `$o | del(.c.d)`,
		`$xs | map(select(.n > 1)) | .[0].name`, `$o | .c |= with_entries(.key |= ascii_upcase)`,
		`$s | [splits("a")]`, `$s | ltrimstr("a")`, `[$xs[] | .name] | join(",")`,
		`$o | .b as [$x, $y] | {$x, $y}`, `$o | . as {b: [$x]} ?// [$x] | $x`, `$xs | [.[] | to_entries[]]`,
		`[$o | paths(type == "boolean")]`, `$o | getpath(["b", 1])`, `$o | delpaths([["a"]])`,
		`[$xs[] | {(.name): .n}] | add`, `$o | .b |= map(length)`, `[$o | .b[], .c[]]`,
		`$o | flatten`, `$xs | flatten`, `$s as $k | {$k: [1]}`,
		`$o | del(.a | select(. == 1)) | .a`, `$o | del(.[] | numbers) | .a`,
	} {
		e, err := scenario.CompileExpr(src, []string{"o", "xs", "s"})
		if err != nil {
			t.Fatal(err)
		}
		inferred := e.Infer(inferTypes())
		v, err := e.Eval(context.Background(), inferEnv)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if !containsType(inferred, scenario.TypeOf(v)) {
			t.Errorf("%s: 推論した型 %s は値 %v (%s) を含みません", src, inferred, v, scenario.TypeOf(v))
		}
	}
}

// containsType は、型 v の値が必ず型 t に当てはまるかを返す。
func containsType(t, v *scenario.Type) bool {
	if t.Unknown {
		return true
	}
	if v.Unknown || v.Kinds&^t.Kinds != 0 {
		return false
	}
	if v.Kinds&scenario.KArray != 0 && v.Elem != nil && (t.Elem == nil || !containsType(t.Elem, v.Elem)) {
		return false
	}
	if v.Kinds&scenario.KObject != 0 {
		if t.Fields == nil {
			if t.Rest == nil {
				return true
			}
			for _, f := range v.Fields {
				if !containsType(t.Rest, f) {
					return false
				}
			}
			return true
		}
		for k, f := range v.Fields {
			tf, ok := t.Fields[k]
			if !ok || !containsType(tf, f) {
				return false
			}
		}
		for k, tf := range t.Fields {
			if _, ok := v.Fields[k]; !ok && !tf.Has(scenario.KNull) {
				return false
			}
		}
	}
	return true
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

// null のステップと関数は、読むときに断る(静的チェックや実行に渡さない)。
func TestParseRejectsNulls(t *testing.T) {
	for src, want := range map[string]string{
		`{"steps": [null]}`: "main に空のステップ",
		`{"steps": [{"id": "c", "if": "true", "then": [null]}]}`: "c/then に空のステップ",
		`{"functions": {"f": null}, "steps": []}`:                "関数 f の中身がありません",
	} {
		if _, err := scenario.Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", src, err)
		}
	}
}

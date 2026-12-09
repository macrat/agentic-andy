package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/llm"
)

// script は、決まった答えを順に返す LLM。受け取った依頼を残す。
type script struct {
	replies []*llm.Response
	reqs    []llm.Request
}

func (s *script) Models(context.Context) ([]string, error) { return nil, nil }

func (s *script) Chat(_ context.Context, req llm.Request) (*llm.Response, error) {
	s.reqs = append(s.reqs, req)
	r := s.replies[0]
	s.replies = s.replies[1:]
	return r, nil
}

func load(id string, names ...string) llm.ToolCall {
	b, _ := json.Marshal(loadArgs{Names: names})
	return llm.ToolCall{ID: id, Name: LoadTools, Args: b}
}

type echoArgs struct {
	Text string `json:"text"`
}

func echo(name, guide string) *Tool {
	t := NewTool(name, "説明 "+name, func(_ context.Context, in echoArgs) (string, error) { return in.Text, nil })
	t.Guide = guide
	return t
}

// 最初はツールの名前だけを渡し、説明は定義を読んだときに、Guide は同じものを一度だけ渡す。
func TestToolsAreLoadedOnDemandWithGuideOnce(t *testing.T) {
	llmc := &script{replies: []*llm.Response{
		{ToolCalls: []llm.ToolCall{load("1", "a"), load("2", "b", "c"), {ID: "3", Name: "a", Args: json.RawMessage(`{"text": "hi"}`)}}},
		{Text: "おわり"},
	}}
	ag := &Agent{Client: llmc, System: "役割", Tools: []*Tool{echo("a", "書き方"), echo("b", "書き方"), echo("c", "")}}
	history, answer, err := ag.Run(context.Background(), []llm.Message{{Role: "user", Text: "やって"}})
	if err != nil || answer != "おわり" {
		t.Fatal(answer, err)
	}
	if sys := llmc.reqs[0].System; strings.Contains(sys, "説明") || !strings.Contains(sys, "- a\n") {
		t.Fatalf("最初に渡すもの: %q", sys)
	}
	if len(llmc.reqs[0].Tools) != 1 {
		t.Fatalf("最初から定義を渡している: %+v", llmc.reqs[0].Tools)
	}
	results := map[string]string{}
	for _, m := range history {
		if m.Role == "tool" {
			results[m.ToolCallID] = m.Text
		}
	}
	if !strings.Contains(results["1"], "書き方") || strings.Contains(results["2"], "書き方") || results["3"] != "hi" {
		t.Fatalf("%q", results)
	}
	if len(llmc.reqs[1].Tools) != 4 {
		t.Fatalf("読んだツールが呼べない: %+v", llmc.reqs[1].Tools)
	}
}

// 説明を渡した load_tools の結果を会話から捨てたら、説明をまた渡す。呼び出しの ID を使い回すサーバーでも、
// 答えのない load_tools は読んだものとしない。
func TestGuideIsGivenAgainAfterTrimmedHistory(t *testing.T) {
	ag := &Agent{Tools: []*Tool{echo("a", "書き方"), echo("b", "書き方")}}
	args := func(names ...string) json.RawMessage { b, _ := json.Marshal(loadArgs{Names: names}); return b }
	// a を読んで説明を受け取った発言は捨てられ、b を読んだ(説明のない)結果だけが残っている。
	trimmed := []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{load("call_0", "b")}},
		{Role: "tool", ToolCallID: "call_0", ToolName: LoadTools, Text: `{"loaded": [{"name": "b"}]}`},
	}
	if out := ag.loadTools(trimmed, args("a")); !strings.Contains(out, "書き方") {
		t.Fatalf("説明をまた渡しません: %s", out)
	}
	// 次の答えで同じ ID の load_tools がまだ答えられていなければ、読んだものにしない。
	reused := append(trimmed, llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{load("call_0", "a")}})
	if got := loaded(reused); len(got) != 1 || got[0] != "b" {
		t.Fatalf("答えのない呼び出しを読んだものにしました: %v", got)
	}
}

type color string

func (color) Enum() []any { return []any{"red", "blue"} }

func TestJSONSchemaEnum(t *testing.T) {
	type item struct {
		Colors []color `json:"colors"`
		Maybe  *color  `json:"maybe,omitempty"` // 省けるものはポインターにする
	}
	s := JSONSchema[item]()
	if got := s.Properties["colors"].Items.Enum; len(got) != 2 || got[0] != "red" {
		t.Fatalf("enum: %v", got)
	}
	if got := s.Properties["maybe"].Enum; len(got) != 2 {
		t.Fatalf("ポインターの enum: %+v", s.Properties["maybe"])
	}
}

// LLM に渡すスキーマには、型の配列と true のスキーマを入れない(受け付けない LLM があるため)。
func TestSchemaForLLMIsPlain(t *testing.T) {
	type args struct {
		State any            `json:"state"`
		List  []any          `json:"list"`
		Names []string       `json:"names"`
		Q     map[string]any `json:"q"`
		X     *any           `json:"x,omitempty"`
	}
	b, err := json.Marshal(SchemaFor[args]())
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); strings.Contains(got, "true") || strings.Contains(got, `"null"`) {
		t.Fatalf("%s", got)
	}
}

// 中止されたら、同じ答えの残りのツールは呼ばない。
func TestCanceledRunSkipsRemainingTools(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := false
	stop := NewTool("stop", "止める", func(context.Context, echoArgs) (string, error) { cancel(); return "止めた", nil })
	after := NewTool("after", "あと", func(context.Context, echoArgs) (string, error) { ran = true; return "", nil })
	llmc := &script{replies: []*llm.Response{
		{ToolCalls: []llm.ToolCall{load("1", "stop", "after")}},
		{ToolCalls: []llm.ToolCall{{ID: "2", Name: "stop", Args: json.RawMessage(`{}`)}, {ID: "3", Name: "after", Args: json.RawMessage(`{}`)}}},
		{Text: "おわり"},
	}}
	ag := &Agent{Client: llmc, Tools: []*Tool{stop, after}}
	history, _, _ := ag.Run(ctx, []llm.Message{{Role: "user", Text: "やって"}})
	if ran {
		t.Fatal("中止したあとでツールを呼びました")
	}
	if last := history[len(history)-2]; last.ToolCallID != "3" || last.Text != "中止されました" {
		t.Fatalf("%+v", last)
	}
}

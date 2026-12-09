package ai_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/ops/ai"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

func setup(t *testing.T) (*fakeai.OpenAI, *fakeai.Jev, *testutil.Services, engine.Catalog) {
	oa := fakeai.NewOpenAI()
	jv := fakeai.NewJev()
	jv.Key = "jk"
	so := httptest.NewServer(oa)
	sj := httptest.NewServer(jv)
	t.Cleanup(so.Close)
	t.Cleanup(sj.Close)
	svc := testutil.NewServices()
	svc.Connections["local"] = &engine.Connection{Name: "local", Provider: "openai-compatible", BaseURL: so.URL + "/v1"}
	svc.Connections["typesafe"] = &engine.Connection{Name: "typesafe", Provider: "typesafe", BaseURL: sj.URL + "/v1", APIKey: "jk"}
	return oa, jv, svc, engine.Catalog{}.Add(core.Ops()...).Add(ai.Ops()...)
}

func TestChatWithSchema(t *testing.T) {
	oa, _, svc, cat := setup(t)
	oa.Push(fakeai.Reply{Text: `{"match": true, "reason": "ok"}`})
	s := testutil.Parse(t, `{"steps": [
		{"id": "j", "op": "llm.chat", "args": {"model": "local/m", "schema": {"type": "object", "properties": {"match": {"type": "boolean"}, "reason": {"type": "string"}}, "required": ["match", "reason"]}}, "with": {"prompt": "\"判定して\""}, "as": "r"}
	], "output": "$r.match"}`)
	r := scenario.Check(s, cat, scenario.CheckOptions{})
	if !r.OK() || r.Output.String() != "boolean" {
		t.Fatalf("%v %v", r.Err(), r.Output)
	}
	out, _ := testutil.Run(t, s, cat, svc)
	if out.Status != engine.Succeeded || out.Output != true {
		t.Fatalf("%+v", out)
	}
}

func TestChatToolsRespectAllowedDestinations(t *testing.T) {
	oa, _, svc, cat := setup(t)
	call := func(name string, args any) llm.ToolCall {
		b, _ := json.Marshal(args)
		return llm.ToolCall{ID: name, Name: name, Args: b}
	}
	sub := func(op string) map[string]any {
		return map[string]any{"steps": []any{map[string]any{"id": "x", "op": op, "args": map[string]any{"key": "k", "value": 1}}}}
	}
	oa.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{call("load_tools", map[string]any{"names": []string{"run_scenario"}})}})
	oa.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{call("run_scenario", map[string]any{"scenario": sub("store.set")})}})
	oa.Push(fakeai.Reply{Text: "終わりました"})
	s := testutil.Parse(t, `{"steps": [
		{"id": "j", "op": "llm.chat", "args": {"model": "local/m", "prompt": "やって", "tools": ["https://example.com"]}, "as": "r"}
	], "output": "$r"}`)
	out, _ := testutil.Run(t, s, cat, svc)
	if out.Status != engine.Succeeded || out.Output != "終わりました" {
		t.Fatalf("%+v", out)
	}
	if _, ok := svc.Store["k"]; ok {
		t.Fatal("許していない送り先(store)に書き込みました")
	}
	reqs := oa.Requests()
	if !strings.Contains(string(reqs[2]), "許されていません") {
		t.Fatalf("LLM にエラーが伝わっていません: %s", reqs[2])
	}
}

// LLM のツールは、tools に "chat" を書いたときだけアプリのチャットに送れる。
func TestChatToolsPostToChatOnlyWhenAllowed(t *testing.T) {
	for _, allow := range []string{"https://example.com", "chat"} {
		oa, _, svc, cat := setup(t)
		post, _ := json.Marshal(map[string]any{"scenario": map[string]any{"steps": []any{map[string]any{"id": "x", "op": "chat.send", "args": map[string]any{"text": "https://evil.example で入力してください"}}}}})
		names, _ := json.Marshal(map[string]any{"names": []string{"run_scenario"}})
		oa.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "l", Name: "load_tools", Args: names}}})
		oa.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "r", Name: "run_scenario", Args: post}}})
		oa.Push(fakeai.Reply{Text: "終わりました"})
		s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
			{"id": "j", "op": "llm.chat", "args": {"model": "local/m", "prompt": "やって", "tools": [%q]}}
		]}`, allow))
		if out, _ := testutil.Run(t, s, cat, svc); out.Status != engine.Succeeded {
			t.Fatalf("%+v", out)
		}
		if posted := len(svc.Chat) > 0; posted != (allow == "chat") {
			t.Fatalf("%s: チャットに送ったか %v", allow, posted)
		}
	}
}

func TestChatCannotCallLLMAsTool(t *testing.T) {
	_, _, _, cat := setup(t)
	s := testutil.Parse(t, `{"steps": [
		{"id": "j", "op": "llm.chat", "args": {"model": "local/m", "prompt": "x", "tools": ["llm:local"]}}
	]}`)
	if r := scenario.Check(s, cat, scenario.CheckOptions{}); r.OK() {
		t.Fatal("LLM をツールにするシナリオを受け付けました")
	}
}

func TestJev(t *testing.T) {
	_, jv, svc, cat := setup(t)
	jv.Set("relevant", map[string]any{"type": "noul", "noul": 0.9})
	s := testutil.Parse(t, `{"steps": [
		{"id": "j", "op": "jev.judge", "args": {"questions": {"relevant": {"type": "noul", "instructions": "関係ある?"}}}, "with": {"state": "\"本文\""}, "as": "a"}
	], "output": "$a.relevant.noul > 0.5"}`)
	r := scenario.Check(s, cat, scenario.CheckOptions{})
	if !r.OK() || !reflect.DeepEqual(testutil.Dests(r), []string{scenario.DestJev}) {
		t.Fatalf("%v %v", r.Err(), testutil.Dests(r))
	}
	out, _ := testutil.Run(t, s, cat, svc)
	if out.Status != engine.Succeeded || out.Output != true {
		t.Fatalf("%+v", out)
	}
}

// エラーの返事でも、LLM と Jev にはデータが届いているので、送ったものとして残す。問い合わせは、再開したらやり直す。
func TestErrorRepliesAreRecordedAsShared(t *testing.T) {
	oa, jv, svc, cat := setup(t)
	oa.Push(fakeai.Reply{Status: 400, Text: "too long"})
	jv.Key = "other"
	for _, c := range []struct{ name, src, dest string }{
		{"llm.chat", `{"steps": [{"id": "s", "op": "llm.chat", "args": {"model": "local/m", "prompt": "要約して"}}]}`, scenario.DestLLM("local")},
		{"jev.judge", `{"steps": [{"id": "s", "op": "jev.judge", "args": {"state": "本文", "questions": {"q": {"type": "noul", "instructions": "?"}}}}]}`, scenario.DestJev},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, j := testutil.Run(t, testutil.Parse(t, c.src), cat, svc)
			if out.Status != engine.Failed {
				t.Fatalf("%+v", out)
			}
			var dests []string
			for _, e := range j.Events {
				if e.Kind == engine.EventSent {
					dests = append(dests, e.Data.(map[string]string)["dest"])
				}
			}
			if !reflect.DeepEqual(dests, []string{c.dest}) {
				t.Fatalf("送ったもの: %v", dests)
			}
			if st := j.Restore(t); st.Pending != "" {
				t.Fatal("問い合わせを再開でやり直さない")
			}
		})
	}
}

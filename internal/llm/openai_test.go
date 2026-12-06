package llm_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
)

func TestOpenAI(t *testing.T) {
	rec, url := newRecorder(t, `{
		"id": "x", "object": "chat.completion", "created": 0, "model": "test-model",
		"choices": [{"index": 0, "finish_reason": "tool_calls", "message": {
			"role": "assistant", "content": "もう一度",
			"tool_calls": [
				{"id": "call_3", "type": "function", "function": {"name": "lookup", "arguments": "{\"q\":\"c\"}"}},
				{"id": "call_4", "type": "function", "function": {"name": "lookup", "arguments": "壊れた"}}
			]
		}}]
	}`)
	c, err := llm.New("openai", url+"/v1", "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	req := conversation()
	req.JSONSchema = answerSchema
	req.MaxTokens = 100
	res, err := c.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	path, header, b := rec.last()
	if path != "/v1/chat/completions" {
		t.Errorf("path = %s", path)
	}
	if got := header.Get("Authorization"); got != "Bearer secret" {
		t.Errorf("Authorization = %q", got)
	}
	expect(t, b, "model", "test-model")
	expect(t, b, "max_completion_tokens", 100)
	expect(t, b, "messages.0", map[string]any{"role": "system", "content": "あなたは助手です"})
	expect(t, b, "messages.1.role", "user")
	expect(t, b, "messages.1.content.0", map[string]any{"type": "text", "text": "この画像は?"})
	expect(t, b, "messages.1.content.1.type", "image_url")
	expect(t, b, "messages.1.content.1.image_url.url", "data:image/png;base64,UE5H")
	expect(t, b, "messages.2.role", "assistant")
	expect(t, b, "messages.2.content", "調べます")
	expect(t, b, "messages.2.tool_calls.1", map[string]any{
		"id": "call_2", "type": "function",
		"function": map[string]any{"name": "lookup", "arguments": `{"q":"b"}`},
	})
	expect(t, b, "messages.3", map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "答えA"})
	expect(t, b, "messages.4.tool_call_id", "call_2")
	expect(t, b, "tools.0", map[string]any{"type": "function", "function": map[string]any{
		"name": "lookup", "description": "調べる", "parameters": conversation().Tools[0].Schema,
	}})
	expect(t, b, "response_format", map[string]any{"type": "json_schema", "json_schema": map[string]any{
		"name": "output", "strict": false, "schema": answerSchema,
	}})

	want := &llm.Response{Text: "もう一度", ToolCalls: []llm.ToolCall{
		{ID: "call_3", Name: "lookup", Args: json.RawMessage(`{"q":"c"}`)},
		{ID: "call_4", Name: "lookup", Args: json.RawMessage(`"壊れた"`)},
	}}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("答え = %+v, want %+v", res, want)
	}
}

func TestOpenAIRetry(t *testing.T) {
	rec, url := newRecorder(t, `{"choices":[{"index":0,"message":{"role":"assistant","content":"OK"}}]}`)
	rec.reset(http.StatusTooManyRequests, http.StatusInternalServerError)
	c, _ := llm.New("openai", url, "k", nil)
	res, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "OK" || rec.count() != 3 {
		t.Errorf("text = %q, calls = %d", res.Text, rec.count())
	}

	rec.reset(500, 500, 500, 500)
	if _, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}}); err == nil {
		t.Error("エラーが続いたのに成功しました")
	}
	if rec.count() != 3 {
		t.Errorf("calls = %d, want 3", rec.count())
	}
}

// OpenAI 互換サーバーへは、fakeai を相手にツールの呼び出しを往復させて確かめる。
func TestOpenAICompatible(t *testing.T) {
	fake := fakeai.NewOpenAI()
	srv := newServer(t, fake)
	c, err := llm.New("openai-compatible", srv+"/v1", "", nil)
	if err != nil {
		t.Fatal(err)
	}

	fake.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "lookup", Args: json.RawMessage(`{"q":"x"}`)}}})
	fake.Push(fakeai.Reply{Text: `{"answer":"y"}`})

	req := llm.Request{
		Model:     "local",
		Messages:  []llm.Message{{Role: "user", Text: "x を調べて"}},
		Tools:     conversation().Tools,
		MaxTokens: 50,
	}
	res, err := c.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	want := []llm.ToolCall{{ID: "c1", Name: "lookup", Args: json.RawMessage(`{"q":"x"}`)}}
	if res.Text != "" || !reflect.DeepEqual(res.ToolCalls, want) {
		t.Fatalf("1 回目の答え = %+v", res)
	}

	req.Messages = append(req.Messages,
		llm.Message{Role: "assistant", ToolCalls: res.ToolCalls},
		llm.Message{Role: "tool", ToolCallID: "c1", ToolName: "lookup", Text: "y です"},
	)
	req.JSONSchema = answerSchema
	res, err = c.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != `{"answer":"y"}` || len(res.ToolCalls) != 0 {
		t.Fatalf("2 回目の答え = %+v", res)
	}

	res, err = c.Chat(context.Background(), req)
	if err != nil || res.Text != "OK" {
		t.Fatalf("積んだ答えが尽きたあとの答え = %+v, %v", res, err)
	}

	reqs := fake.Requests()
	if len(reqs) != 3 {
		t.Fatalf("要求の数 = %d", len(reqs))
	}
	var first, second map[string]any
	json.Unmarshal(reqs[0], &first)
	json.Unmarshal(reqs[1], &second)
	// 互換サーバーには max_completion_tokens ではなく max_tokens を送る。
	expect(t, first, "max_tokens", 50)
	if _, ok := first["max_completion_tokens"]; ok {
		t.Error("互換サーバーに max_completion_tokens を送りました")
	}
	if _, ok := first["response_format"]; ok {
		t.Error("JSONSchema が無いのに response_format を送りました")
	}
	expect(t, second, "messages.1.tool_calls.0.id", "c1")
	expect(t, second, "messages.1.tool_calls.0.function.arguments", `{"q":"x"}`)
	expect(t, second, "messages.2", map[string]any{"role": "tool", "tool_call_id": "c1", "content": "y です"})
	expect(t, second, "response_format.json_schema.schema", answerSchema)
}

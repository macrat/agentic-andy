package llm_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/macrat/agentic-andy/internal/llm"
)

func TestAnthropic(t *testing.T) {
	rec, url := newRecorder(t, `{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "test-model",
		"stop_reason": "tool_use",
		"content": [
			{"type": "thinking", "thinking": "", "signature": "s"},
			{"type": "text", "text": "もう"},
			{"type": "text", "text": "一度"},
			{"type": "tool_use", "id": "toolu_3", "name": "lookup", "input": {"q": "c"}}
		],
		"usage": {"input_tokens": 1, "output_tokens": 1}
	}`)
	c, err := llm.New("anthropic", url, "secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	req := conversation()
	req.JSONSchema = answerSchema
	res, err := c.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}

	path, header, b := rec.last()
	if path != "/v1/messages" {
		t.Errorf("path = %s", path)
	}
	if got := header.Get("Authorization"); got != "Bearer secret" {
		t.Errorf("Authorization = %q", got)
	}
	expect(t, b, "model", "test-model")
	expect(t, b, "max_tokens", 8192)
	expect(t, b, "system", []any{map[string]any{"type": "text", "text": "あなたは助手です"}})
	expect(t, b, "messages.0.role", "user")
	expect(t, b, "messages.0.content", []any{
		map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "UE5H"}},
		map[string]any{"type": "text", "text": "この画像は?"},
	})
	expect(t, b, "messages.1.role", "assistant")
	expect(t, b, "messages.1.content", []any{
		map[string]any{"type": "text", "text": "調べます"},
		map[string]any{"type": "tool_use", "id": "call_1", "name": "lookup", "input": map[string]any{"q": "a"}},
		map[string]any{"type": "tool_use", "id": "call_2", "name": "lookup", "input": map[string]any{"q": "b"}},
	})
	// 続いた 2 つのツールの答えは、1 つの user の発言にまとめる。
	expect(t, b, "messages.2.role", "user")
	expect(t, b, "messages.2.content", []any{
		map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": []any{map[string]any{"type": "text", "text": "答えA"}}},
		map[string]any{"type": "tool_result", "tool_use_id": "call_2", "content": []any{map[string]any{"type": "text", "text": "答えB"}}},
	})
	if n := len(at(t, b, "messages").([]any)); n != 3 {
		t.Errorf("発言の数 = %d, want 3", n)
	}
	expect(t, b, "tools.0", map[string]any{
		"name": "lookup", "description": "調べる", "input_schema": conversation().Tools[0].Schema,
	})
	expect(t, b, "output_config.format", map[string]any{"type": "json_schema", "schema": map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"answer": map[string]any{"type": "string"}},
		"required":             []any{"answer"},
		"additionalProperties": false,
	}})

	want := &llm.Response{Text: "もう一度", ToolCalls: []llm.ToolCall{
		{ID: "toolu_3", Name: "lookup", Args: json.RawMessage(`{"q": "c"}`)},
	}}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("答え = %+v, want %+v", res, want)
	}
}

func TestAnthropicMaxTokensAndRefusal(t *testing.T) {
	rec, url := newRecorder(t, `{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "m",
		"stop_reason": "refusal", "stop_details": {"type": "refusal", "category": "cyber", "explanation": "だめ"},
		"content": [], "usage": {"input_tokens": 1, "output_tokens": 1}
	}`)
	c, _ := llm.New("anthropic", url, "k", nil)
	_, err := c.Chat(context.Background(), llm.Request{Model: "m", MaxTokens: 10, Messages: []llm.Message{{Role: "user", Text: "hi"}}})
	if err == nil {
		t.Error("断られたのにエラーになりませんでした")
	}
	_, _, b := rec.last()
	expect(t, b, "max_tokens", 10)
	if _, ok := b["output_config"]; ok {
		t.Error("JSONSchema が無いのに output_config を送りました")
	}
}

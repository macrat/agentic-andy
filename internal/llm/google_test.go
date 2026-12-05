package llm_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/llm"
)

func TestGoogle(t *testing.T) {
	// "c2ln" は "sig" の base64。
	rec, url := newRecorder(t, `{
		"candidates": [{"content": {"role": "model", "parts": [
			{"text": "考え中", "thought": true},
			{"text": "もう一度"},
			{"functionCall": {"name": "lookup", "args": {"q": "c"}}, "thoughtSignature": "c2ln"},
			{"functionCall": {"id": "fc_2", "name": "lookup", "args": {"q": "d"}}}
		]}}]
	}`)
	c, err := llm.New("google", url, "secret", nil)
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
	if !strings.HasSuffix(path, "/models/test-model:generateContent") {
		t.Errorf("path = %s", path)
	}
	if got := header.Get("X-Goog-Api-Key"); got != "secret" {
		t.Errorf("X-Goog-Api-Key = %q", got)
	}
	expect(t, b, "systemInstruction.parts", []any{map[string]any{"text": "あなたは助手です"}})
	expect(t, b, "contents.0", map[string]any{"role": "user", "parts": []any{
		map[string]any{"text": "この画像は?"},
		map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "UE5H"}},
	}})
	expect(t, b, "contents.1", map[string]any{"role": "model", "parts": []any{
		map[string]any{"text": "調べます"},
		map[string]any{"functionCall": map[string]any{"id": "call_1", "name": "lookup", "args": map[string]any{"q": "a"}}},
		map[string]any{"functionCall": map[string]any{"id": "call_2", "name": "lookup", "args": map[string]any{"q": "b"}}},
	}})
	// 並べて呼んだツールの答えは 1 つの発言にまとめる。
	expect(t, b, "contents.2", map[string]any{"role": "user", "parts": []any{
		map[string]any{"functionResponse": map[string]any{"id": "call_1", "name": "lookup", "response": map[string]any{"output": "答えA"}}},
		map[string]any{"functionResponse": map[string]any{"id": "call_2", "name": "lookup", "response": map[string]any{"output": "答えB"}}},
	}})
	expect(t, b, "tools.0.functionDeclarations.0", map[string]any{
		"name": "lookup", "description": "調べる", "parametersJsonSchema": conversation().Tools[0].Schema,
	})
	expect(t, b, "generationConfig.responseMimeType", "application/json")
	expect(t, b, "generationConfig.responseJsonSchema", answerSchema)
	expect(t, b, "generationConfig.maxOutputTokens", 100)

	if res.Text != "もう一度" || len(res.ToolCalls) != 2 {
		t.Fatalf("答え = %+v", res)
	}
	if string(res.ToolCalls[0].Args) != `{"q":"c"}` || res.ToolCalls[0].Name != "lookup" {
		t.Errorf("1 つ目の呼び出し = %+v", res.ToolCalls[0])
	}
	if res.ToolCalls[0].ID == "" || res.ToolCalls[0].ID == res.ToolCalls[1].ID {
		t.Errorf("呼び出しの ID が区別できません: %q, %q", res.ToolCalls[0].ID, res.ToolCalls[1].ID)
	}
	if res.ToolCalls[1].ID != "fc_2" {
		t.Errorf("2 つ目の ID = %q", res.ToolCalls[1].ID)
	}

	// 答えをそのまま会話に足して送ると、署名は呼び出しに付いて戻り、こちらで付けた ID は外れる。
	next := llm.Request{Model: "test-model", Messages: []llm.Message{
		{Role: "user", Text: "調べて"},
		{Role: "assistant", ToolCalls: res.ToolCalls},
		{Role: "tool", ToolCallID: res.ToolCalls[0].ID, ToolName: "lookup", Text: "C"},
		{Role: "tool", ToolCallID: res.ToolCalls[1].ID, ToolName: "lookup", Text: "D"},
	}}
	if _, err := c.Chat(context.Background(), next); err != nil {
		t.Fatal(err)
	}
	_, _, b = rec.last()
	expect(t, b, "contents.1.parts.0", map[string]any{
		"functionCall":     map[string]any{"name": "lookup", "args": map[string]any{"q": "c"}},
		"thoughtSignature": "c2ln",
	})
	expect(t, b, "contents.1.parts.1", map[string]any{
		"functionCall": map[string]any{"id": "fc_2", "name": "lookup", "args": map[string]any{"q": "d"}},
	})
	expect(t, b, "contents.2.parts.0.functionResponse", map[string]any{"name": "lookup", "response": map[string]any{"output": "C"}})
	expect(t, b, "contents.2.parts.1.functionResponse.id", "fc_2")
	for _, key := range []string{"tools", "systemInstruction"} {
		if _, ok := b[key]; ok {
			t.Errorf("使っていない %s を送りました", key)
		}
	}
}

func TestGoogleNeedsToolName(t *testing.T) {
	_, url := newRecorder(t, `{}`)
	c, _ := llm.New("google", url, "k", nil)
	_, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{
		{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "a", Name: "f", Args: json.RawMessage(`{}`)}}},
		{Role: "tool", ToolCallID: "a", Text: "x"},
	}})
	if err == nil {
		t.Error("ToolName が無いのに送れてしまいました")
	}
}

func TestGoogleNoCandidates(t *testing.T) {
	_, url := newRecorder(t, `{"promptFeedback": {"blockReason": "SAFETY"}}`)
	c, _ := llm.New("google", url, "k", nil)
	_, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}})
	if err == nil || !strings.Contains(err.Error(), "SAFETY") {
		t.Errorf("err = %v", err)
	}
}

package fakeai

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func post(t *testing.T, ai AI, path, body string) map[string]any {
	t.Helper()
	res := httptest.NewRecorder()
	ai.Handler().ServeHTTP(res, httptest.NewRequest("POST", path, strings.NewReader(body)))
	var v map[string]any
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func content(v map[string]any) any {
	return v["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]
}

func TestChatEchoesPromptOrFillsSchema(t *testing.T) {
	text := post(t, AI{}, "/v1/chat/completions", `{"model":"m","messages":[
		{"role":"system","content":"挨拶する"},
		{"role":"user","content":[{"type":"text","text":"こんにちは"}]}]}`)
	if got := content(text); got != "挨拶する\nこんにちは" {
		t.Errorf("text = %v", got)
	}
	structured := post(t, AI{}, "/v1/chat/completions", `{"model":"m",
		"messages":[{"role":"user","content":"抜き出す"}],
		"response_format":{"type":"json_schema","json_schema":{"name":"r","schema":{
			"type":"object","properties":{"n":{"type":"number"},"kind":{"enum":["a","b"]},"tags":{"type":"array"}}}}}}`)
	if got := content(structured); got != `{"kind":"a","n":0,"tags":[]}` {
		t.Errorf("structured = %v", got)
	}
}

// リクエストは OpenRouter の API リファレンスの例と同じ形。
func TestSystemOneAnswersEachQuestionType(t *testing.T) {
	got := post(t, AI{}, "/v1/systemone", `{"model":"jev-latest","state":{"ticket":"決済が失敗する"},"questions":{
		"is_bug":{"type":"noul","instructions":"不具合か","criteria":{"true":"はい","false":"いいえ"}},
		"team":{"type":"choice","instructions":"担当","criteria":{"payments":"決済","account":"アカウント"}},
		"urgency":{"type":"score","instructions":"急ぎか","criteria":["低","中","高"]}}}`)
	want := map[string]any{
		"is_bug": map[string]any{"type": "noul", "noul": 1.0},
		"team": map[string]any{"type": "choice", "choice": "payments", "confidence": 1.0,
			"probabilities": map[string]any{"payments": 1.0, "account": 0.0}},
		"urgency": map[string]any{"type": "score", "score": 2.0, "confidence": 1.0,
			"probabilities": map[string]any{"0": 0.0, "1": 0.0, "2": 1.0}},
	}
	if !reflect.DeepEqual(got["answers"], want) {
		t.Errorf("answers = %v", got["answers"])
	}
}

func TestCustomAnswers(t *testing.T) {
	ai := AI{
		Generate: func(prompt string, _ map[string]any) any { return "要約: " + prompt },
		Decide: func(state any, _ string, _ Question) any {
			if strings.Contains(state.(string), "可") {
				return 0.9
			}
			return 0.1
		},
	}
	if got := content(post(t, ai, "/v1/chat/completions", `{"messages":[{"content":"本文"}]}`)); got != "要約: 本文" {
		t.Errorf("text = %v", got)
	}
	got := post(t, ai, "/v1/systemone", `{"state":"リモート可","questions":{"ok":{"type":"noul","instructions":"条件を満たすか"}}}`)
	if p := got["answers"].(map[string]any)["ok"].(map[string]any)["noul"]; p != 0.9 {
		t.Errorf("noul = %v", p)
	}
}

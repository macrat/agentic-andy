package fakeai_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
)

// send は要求を送り、状態コードと JSON の答えを返す。
func send(t *testing.T, h http.Handler, method, path, auth, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	raw, _ := io.ReadAll(w.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s の答えが JSON ではありません: %s", method, path, raw)
	}
	return w.Code, out
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const chatBody = `{"model":"m","messages":[{"role":"user","content":"hi"}]}`

func TestOpenAI(t *testing.T) {
	s := fakeai.NewOpenAI()
	s.Push(fakeai.Reply{Text: "一つ目"})
	s.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{
		{ID: "c1", Name: "f", Args: json.RawMessage(`{"a":1}`)},
		{Name: "g"},
	}})

	code, res := send(t, s, "POST", "/v1/chat/completions", "", chatBody)
	if code != 200 {
		t.Fatalf("code = %d: %v", code, res)
	}
	msg := res["choices"].([]any)[0].(map[string]any)
	if msg["finish_reason"] != "stop" || jsonOf(t, msg["message"]) != `{"content":"一つ目","role":"assistant"}` {
		t.Errorf("1 回目 = %v", msg)
	}
	if res["model"] != "m" || res["object"] != "chat.completion" {
		t.Errorf("1 回目 = %v", res)
	}

	_, res = send(t, s, "POST", "/v1/chat/completions", "", chatBody)
	msg = res["choices"].([]any)[0].(map[string]any)
	m := msg["message"].(map[string]any)
	calls := m["tool_calls"].([]any)
	if msg["finish_reason"] != "tool_calls" || m["content"] != nil || len(calls) != 2 {
		t.Fatalf("2 回目 = %v", msg)
	}
	if got := jsonOf(t, calls[0]); got != `{"function":{"arguments":"{\"a\":1}","name":"f"},"id":"c1","type":"function"}` {
		t.Errorf("1 つ目の呼び出し = %s", got)
	}
	second := calls[1].(map[string]any)
	if second["id"] == "" || jsonOf(t, second["function"]) != `{"arguments":"{}","name":"g"}` {
		t.Errorf("2 つ目の呼び出し = %v", second)
	}

	_, res = send(t, s, "POST", "/v1/chat/completions", "", chatBody)
	if got := res["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"]; got != "OK" {
		t.Errorf("積んだ答えが尽きたあと = %v", got)
	}

	if got := s.Requests(); len(got) != 3 || string(got[0]) != chatBody {
		t.Errorf("Requests = %s", got)
	}
}

func TestOpenAIErrors(t *testing.T) {
	s := fakeai.NewOpenAI()
	for _, tt := range []struct {
		method, path, body string
		code               int
	}{
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true}`, 400},
		{"POST", "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`, 400},
		{"POST", "/v1/chat/completions", `{"model":"m","messages":[]}`, 400},
		{"POST", "/v1/chat/completions", `{`, 400},
		{"GET", "/v1/chat/completions", ``, 405},
		{"GET", "/v1/other", ``, 404},
	} {
		code, res := send(t, s, tt.method, tt.path, "", tt.body)
		if code != tt.code {
			t.Errorf("%s %s %s: code = %d, want %d", tt.method, tt.path, tt.body, code, tt.code)
		}
		if e, ok := res["error"].(map[string]any); !ok || e["message"] == "" {
			t.Errorf("%s %s %s: エラーの形が違います: %v", tt.method, tt.path, tt.body, res)
		}
	}
	if n := len(s.Requests()); n != 0 {
		t.Errorf("エラーの要求を %d 個記録しました", n)
	}
}

func TestOpenAIModels(t *testing.T) {
	code, res := send(t, fakeai.NewOpenAI(), "GET", "/v1/models", "", "")
	if code != 200 || res["object"] != "list" || len(res["data"].([]any)) == 0 {
		t.Errorf("code = %d, res = %v", code, res)
	}
}

func TestOpenAIConcurrent(t *testing.T) {
	s := fakeai.NewOpenAI()
	const n = 20
	for i := range n {
		s.Push(fakeai.Reply{Text: fmt.Sprint(i)})
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[string]bool{}
	for range n {
		wg.Go(func() {
			_, res := send(t, s, "POST", "/v1/chat/completions", "", chatBody)
			text := res["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"].(string)
			mu.Lock()
			seen[text] = true
			mu.Unlock()
		})
	}
	wg.Wait()
	if len(seen) != n || len(s.Requests()) != n {
		t.Errorf("答え %d 種類、要求 %d 個", len(seen), len(s.Requests()))
	}
}

const jevBody = `{
	"model": "jev-1",
	"state": {"page": "x"},
	"questions": {
		"ok": {"type": "noul"},
		"color": {"type": "choice", "criteria": {"red": "赤", "blue": "青", "green": "緑"}},
		"level": {"type": "score", "criteria": ["低い", "中くらい", "高い"]}
	}
}`

func TestJevDefaults(t *testing.T) {
	j := fakeai.NewJev()
	code, res := send(t, j, "POST", "/v1/systemone", "Bearer k", jevBody)
	if code != 200 {
		t.Fatalf("code = %d: %v", code, res)
	}
	want := map[string]any{
		"ok":    map[string]any{"type": "noul", "noul": 0.5},
		"color": map[string]any{"type": "choice", "choice": "red", "confidence": 1.0, "probabilities": map[string]any{"red": 1.0, "blue": 0.0, "green": 0.0}},
		"level": map[string]any{"type": "score", "score": 0.0, "confidence": 1.0, "legend": "低い", "probabilities": map[string]any{"0": 1.0}},
	}
	if !reflect.DeepEqual(res["answers"], want) {
		t.Errorf("answers = %s", jsonOf(t, res["answers"]))
	}
	if res["model"] != "jev-1" {
		t.Errorf("model = %v", res["model"])
	}
	usage := res["usage"].(map[string]any)
	if _, ok := usage["input_tokens"]; !ok {
		t.Errorf("usage = %v", usage)
	}
	if _, ok := usage["output_tokens"]; !ok {
		t.Errorf("usage = %v", usage)
	}
	if got := j.Requests(); len(got) != 1 || string(got[0]) != jevBody {
		t.Errorf("Requests = %s", got)
	}
}

func TestJevSet(t *testing.T) {
	j := fakeai.NewJev()
	j.Set("ok", map[string]any{"noul": 0.9})
	j.Set("color", map[string]any{"type": "choice", "choice": "blue", "confidence": 0.7, "probabilities": map[string]any{"blue": 0.7, "red": 0.3}})
	_, res := send(t, j, "POST", "/v1/systemone", "Bearer k", jevBody)
	answers := res["answers"].(map[string]any)
	if got := jsonOf(t, answers["ok"]); got != `{"noul":0.9,"type":"noul"}` {
		t.Errorf("ok = %s", got)
	}
	if got := answers["color"].(map[string]any)["choice"]; got != "blue" {
		t.Errorf("color = %v", got)
	}
}

func TestJevAuth(t *testing.T) {
	j := fakeai.NewJev()
	if code, _ := send(t, j, "POST", "/v1/systemone", "", jevBody); code != 401 {
		t.Errorf("鍵なし: code = %d", code)
	}
	if code, _ := send(t, j, "POST", "/v1/systemone", "Basic k", jevBody); code != 401 {
		t.Errorf("Bearer でない: code = %d", code)
	}
	j.Key = "right"
	if code, _ := send(t, j, "POST", "/v1/systemone", "Bearer wrong", jevBody); code != 401 {
		t.Errorf("違う鍵: code = %d", code)
	}
	if code, _ := send(t, j, "POST", "/v1/systemone", "Bearer right", jevBody); code != 200 {
		t.Errorf("正しい鍵: code = %d", code)
	}
}

func TestJevValidation(t *testing.T) {
	j := fakeai.NewJev()
	for _, tt := range []struct {
		body string
		loc  string // エラーのどれかがこの場所を指すこと
	}{
		{`[]`, `["body"]`},
		{`{"state":1,"questions":{"a":{"type":"noul"}}}`, `["body","model"]`},
		{`{"model":"m","questions":{"a":{"type":"noul"}}}`, `["body","state"]`},
		{`{"model":"m","state":1}`, `["body","questions"]`},
		{`{"model":"m","state":1,"questions":[]}`, `["body","questions"]`},
		{`{"model":"m","state":1,"questions":{"a":{}}}`, `["body","questions","a","type"]`},
		{`{"model":"m","state":1,"questions":{"a":{"type":"yesno"}}}`, `["body","questions","a","type"]`},
		{`{"model":"m","state":1,"questions":{"a":{"type":"choice","criteria":["x"]}}}`, `["body","questions","a","criteria"]`},
		{`{"model":"m","state":1,"questions":{"a":{"type":"choice","criteria":{}}}}`, `["body","questions","a","criteria"]`},
		{`{"model":"m","state":1,"questions":{"a":{"type":"score","criteria":{"x":"y"}}}}`, `["body","questions","a","criteria"]`},
		{`{"model":"m","state":1,"questions":{"a":{"type":"score","criteria":["1","2","3","4","5","6","7","8","9","10","11"]}}}`, `["body","questions","a","criteria"]`},
	} {
		code, res := send(t, j, "POST", "/v1/systemone", "Bearer k", tt.body)
		if code != 422 {
			t.Errorf("%s: code = %d", tt.body, code)
			continue
		}
		found := false
		for _, d := range res["detail"].([]any) {
			d := d.(map[string]any)
			if d["msg"] == "" || d["type"] == "" {
				t.Errorf("%s: エラーの形が違います: %v", tt.body, d)
			}
			if jsonOf(t, d["loc"]) == tt.loc {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: %s を指すエラーがありません: %v", tt.body, tt.loc, res["detail"])
		}
	}
	if n := len(j.Requests()); n != 0 {
		t.Errorf("エラーの要求を %d 個記録しました", n)
	}
}

func TestJevRoutes(t *testing.T) {
	j := fakeai.NewJev()
	if code, _ := send(t, j, "GET", "/v1/systemone", "Bearer k", ""); code != 405 {
		t.Errorf("GET: code = %d", code)
	}
	if code, _ := send(t, j, "POST", "/v1/other", "Bearer k", jevBody); code != 404 {
		t.Errorf("知らないパス: code = %d", code)
	}
}

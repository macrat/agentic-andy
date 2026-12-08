package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/macrat/agentic-andy/internal/llm"
)

// recorder は受け取った要求を記録し、決まった答えを返すテスト用サーバー。
type recorder struct {
	mu      sync.Mutex
	path    string
	header  http.Header
	body    map[string]any
	calls   int
	status  []int // 呼ばれた回ごとの状態コード。足りなければ 200。
	respond string
}

func newRecorder(t *testing.T, respond string) (*recorder, string) {
	t.Helper()
	rec := &recorder{respond: respond}
	return rec, newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.calls++
		rec.path = r.URL.Path
		rec.header = r.Header.Clone()
		rec.body = nil
		if err := json.Unmarshal(raw, &rec.body); err != nil {
			t.Errorf("要求の本文が JSON ではありません: %v: %s", err, raw)
		}
		w.Header().Set("Content-Type", "application/json")
		if rec.calls <= len(rec.status) && rec.status[rec.calls-1] != http.StatusOK {
			w.WriteHeader(rec.status[rec.calls-1])
			io.WriteString(w, `{"error":{"message":"だめです","type":"server_error"}}`)
			return
		}
		io.WriteString(w, rec.respond)
	}))
}

// last は最後に受け取った要求を返す。
func (r *recorder) last() (path string, header http.Header, body map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.path, r.header, r.body
}

// reset は呼ばれた回数を 0 に戻し、回ごとの状態コードを決め直す。
func (r *recorder) reset(status ...int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = 0
	r.status = status
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func newServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// at は JSON を読んだ値から、"messages.0.content" のような道筋の値を取り出す。
func at(t *testing.T, v any, path string) any {
	t.Helper()
	for _, key := range strings.Split(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			v = x[key]
		case []any:
			var i int
			if err := json.Unmarshal([]byte(key), &i); err != nil || i >= len(x) {
				t.Fatalf("%s: %s 番目がありません", path, key)
			}
			v = x[i]
		default:
			t.Fatalf("%s: %s の手前が object でも配列でもありません: %#v", path, key, v)
		}
	}
	return v
}

func expect(t *testing.T, v any, path string, want any) {
	t.Helper()
	got := at(t, v, path)
	// 数値などの型をそろえるため、want も JSON を通す。
	b, _ := json.Marshal(want)
	var w any
	json.Unmarshal(b, &w)
	if !reflect.DeepEqual(got, w) {
		t.Errorf("%s = %#v, want %#v", path, got, w)
	}
}

// conversation は、画像、ツールの呼び出しとその答えを含む会話。どのプロバイダーのテストでも使う。
func conversation() llm.Request {
	return llm.Request{
		Model:  "test-model",
		System: "あなたは助手です",
		Messages: []llm.Message{
			{Role: "user", Text: "この画像は?", Images: []llm.Image{{MIME: "image/png", Data: []byte("PNG")}}},
			{Role: "assistant", Text: "調べます", ToolCalls: []llm.ToolCall{
				{ID: "call_1", Name: "lookup", Args: json.RawMessage(`{"q":"a"}`)},
				{ID: "call_2", Name: "lookup", Args: json.RawMessage(`{"q":"b"}`)},
			}},
			{Role: "tool", ToolCallID: "call_1", ToolName: "lookup", Text: "答えA"},
			{Role: "tool", ToolCallID: "call_2", ToolName: "lookup", Text: "答えB"},
		},
		Tools: []llm.Tool{{
			Name:        "lookup",
			Description: "調べる",
			Schema: map[string]any{
				"type":       "object",
				"properties": map[string]any{"q": map[string]any{"type": "string"}},
				"required":   []any{"q"},
			},
		}},
	}
}

var answerSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"answer": map[string]any{"type": "string"}},
	"required":   []any{"answer"},
}

func TestNew(t *testing.T) {
	for _, p := range llm.Providers {
		baseURL := ""
		if p == "openai-compatible" {
			baseURL = "http://127.0.0.1:1/v1"
		}
		if _, err := llm.New(p, baseURL, "key", nil); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := llm.New("openai-compatible", "", "key", nil); err == nil {
		t.Error("openai-compatible にベース URL が無くても作れてしまいました")
	}
	if _, err := llm.New("unknown", "", "key", nil); err == nil {
		t.Error("知らないプロバイダーで作れてしまいました")
	}
}

func TestBadMessages(t *testing.T) {
	c, err := llm.New("openai-compatible", "http://127.0.0.1:1/v1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, msgs := range [][]llm.Message{
		{{Role: "system", Text: "x"}},
		{{Role: "tool", Text: "x"}},
		{{Role: "assistant", Images: []llm.Image{{MIME: "image/png"}}}},
	} {
		if _, err := c.Chat(context.Background(), llm.Request{Model: "m", Messages: msgs}); err == nil {
			t.Errorf("%+v が通ってしまいました", msgs)
		}
	}
}

// エラーの文に API キーが入らないこと。
func TestErrorHidesKey(t *testing.T) {
	for _, p := range llm.Providers {
		// 接続先がエラーの文に受け取ったキーを入れて返すこともある(OpenAI 互換の中継サーバーなど)。
		url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			io.WriteString(w, `{"error": {"message": "invalid key very-secret-key", "type": "invalid_request_error", "code": 401, "status": "UNAUTHENTICATED"}}`)
		}))
		c, err := llm.New(p, url+"/v1", "very-secret-key", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "hi"}}})
		if err == nil {
			t.Errorf("%s: 401 なのに成功しました", p)
		} else if strings.Contains(err.Error(), "very-secret-key") {
			t.Errorf("%s: エラーの文に API キーが入っています: %v", p, err)
		}
	}
}

// どのプロバイダーでも、接続先が返すモデルの一覧を、Request.Model に渡せる名前で返す。
func TestModels(t *testing.T) {
	cases := []struct {
		provider, path, body string
		want                 []string
	}{
		// OpenAI は答えを作れないモデル(埋め込み・音声など)を除く。
		{"openai", "/models", `{"object": "list", "data": [{"id": "gpt-a", "object": "model"}, {"id": "text-embedding-3-small", "object": "model"}, {"id": "tts-1", "object": "model"}, {"id": "o3-pro", "object": "model"}, {"id": "gpt-b", "object": "model"}, {"id": "ft:gpt-b:org:image-captioner:x", "object": "model"}, {"id": "google/gemini-2.5-pro", "object": "model"}]}`, []string{"gpt-a", "gpt-b", "ft:gpt-b:org:image-captioner:x", "google/gemini-2.5-pro"}},
		{"openai-compatible", "/models", `{"object": "list", "data": [{"id": "local-llm", "object": "model"}]}`, []string{"local-llm"}},
		{"anthropic", "/v1/models", `{"data": [{"id": "claude-a", "type": "model", "display_name": "A", "created_at": "2026-01-01T00:00:00Z"}], "has_more": false, "first_id": "claude-a", "last_id": "claude-a"}`, []string{"claude-a"}},
		// Google は文章を作れないモデル(埋め込みなど)を除き、"models/" を外す。
		{"google", "/models", `{"models": [{"name": "models/gemini-a", "supportedGenerationMethods": ["generateContent", "countTokens"]}, {"name": "models/embedding", "supportedGenerationMethods": ["embedContent"]}, {"name": "models/gemini-a-preview-tts", "supportedGenerationMethods": ["generateContent"]}, {"name": "models/gemini-a-image", "supportedGenerationMethods": ["generateContent"]}]}`, []string{"gemini-a"}},
	}
	for _, c := range cases {
		t.Run(c.provider, func(t *testing.T) {
			var gotPath, gotKey string
			url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotKey = r.Header.Get("Authorization") + r.Header.Get("X-Api-Key") + r.Header.Get("X-Goog-Api-Key")
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, c.body)
			}))
			client, err := llm.New(c.provider, url, "secret", nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.Models(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) || !strings.HasSuffix(gotPath, c.path) || !strings.Contains(gotKey, "secret") {
				t.Errorf("got %v (path %s, key %q)", got, gotPath, gotKey)
			}
		})
	}
}

// ツールを呼ばせないとき、Anthropic には会話の中の呼び出しを読めるようにツールの定義を渡して呼び出しを止め(定義がないと断る)、
// OpenAI には定義を渡さない(会話の中の呼び出しに定義は要らず、JSON の答えとツールを一緒に受け付けないサーバーがある)。
func TestNoToolCalls(t *testing.T) {
	for _, c := range []struct {
		provider, reply string
		tools           bool
	}{
		{"anthropic", `{"id": "msg_1", "type": "message", "role": "assistant", "model": "m", "stop_reason": "end_turn",
			"content": [{"type": "text", "text": "{}"}], "usage": {"input_tokens": 1, "output_tokens": 1}}`, true},
		{"openai", `{"id": "x", "object": "chat.completion", "created": 0, "model": "m",
			"choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "{}"}}]}`, false},
	} {
		t.Run(c.provider, func(t *testing.T) {
			rec, url := newRecorder(t, c.reply)
			base := url
			if c.provider == "openai" {
				base += "/v1"
			}
			cl, _ := llm.New(c.provider, base, "k", nil)
			req := conversation()
			req.JSONSchema, req.NoToolCalls = answerSchema, true
			if _, err := cl.Chat(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			_, _, b := rec.last()
			tools, _ := b["tools"].([]any)
			if c.tools {
				expect(t, b, "tool_choice.type", "none")
				if len(tools) == 0 {
					t.Error("ツールの定義を渡しません")
				}
			} else if len(tools) != 0 || b["tool_choice"] != nil {
				t.Errorf("ツールを渡しました: %v %v", tools, b["tool_choice"])
			}
		})
	}
}

// 一覧の API がない OpenAI 互換のサーバーは、答えを作る API があれば ErrNoModelList(つながっている)とし、
// どちらもなければ URL のまちがいとしてエラーにする。
func TestCompatibleWithoutModelList(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		noList bool
	}{
		{"要求のエラー", http.StatusBadRequest, `{"error": {"message": "messages is required"}}`, true},
		{"モデルがないという 404", http.StatusNotFound, `{"error": {"message": "model \"\" not found, try pulling it first", "type": "api_error"}}`, true},
		{"API がない", http.StatusNotFound, `404 page not found`, false},
		{"detail だけのモデルがないという 404", http.StatusNotFound, `{"detail": "The model does not exist"}`, true},
		{"モデルを知らないという 404", http.StatusNotFound, `{"error": "unknown model ''"}`, true},
		{"URL を知らないという 404", http.StatusNotFound, `{"error": {"message": "Unknown request URL: POST /models-gw/v1/chat/completions", "code": "unknown_url"}}`, false},
		{"HTML の 404", http.StatusNotFound, `<h1>404 Not Found</h1><a href=models.html>Models</a>`, false},
		{"model の項目がある 404", http.StatusNotFound, `{"message": "Missing Authentication Token", "model": null}`, false},
		{"ホスト名の URL を知らないという 404", http.StatusNotFound, `{"error": {"message": "Unknown request URL: POST localhost:8080/models-gw/v1/chat/completions"}}`, false},
		{"配列のモデルがないという 404", http.StatusNotFound, `{"detail": [{"msg": "model not found"}]}`, true},
		{"errors のモデルがないという 404", http.StatusNotFound, `{"errors": [{"msg": "model not found"}]}`, true},
		{"ほかの項目のモデルがないという 404", http.StatusNotFound, `{"message": "Request failed", "error": "model 'x' not found"}`, true},
		{"モデルを知らないという別の言い方の 404", http.StatusNotFound, `{"error": "model 'x' is unknown"}`, true},
		{"モデルが要るという 404", http.StatusNotFound, `{"detail": "model: Field required"}`, true},
		{"一覧の API の名前を含む 404", http.StatusNotFound, `{"error": "route not found; see models"}`, false},
		{"モデルの API の場所を勧める 404", http.StatusNotFound, `{"error": {"message": "No route. This gateway serves model APIs at /api", "type": "not_found_error"}}`, false},
		{"つないだ言い方のモデルがないという 404", http.StatusNotFound, `{"error": "model-not-found"}`, true},
		{"名前に点のあるモデルがないという 404", http.StatusNotFound, `{"error": "model \"llama3.2\" not found, try pulling it first"}`, true},
		{"パスに model を含む 404", http.StatusNotFound, `{"error": "Unknown request URL: POST /model/v1/chat/completions"}`, false},
		{"モデルの語で始まる別の 404", http.StatusNotFound, `{"error": "Model gateway error: route /x not found"}`, false},
		{"モデルの文書を勧める 404", http.StatusNotFound, `{"error": "Invalid request: see model docs"}`, false},
		{"項目のモデルが要るという 404", http.StatusNotFound, `{"error": "params.model is required"}`, true},
		{"点でつないだモデルがないという 404", http.StatusNotFound, `{"error": "model.not_found"}`, true},
		{"引用符の項目のモデルが要るという 404", http.StatusNotFound, `{"error": "'model' is a required property"}`, true},
		{"言い方が前に来るモデルが要るという 404", http.StatusNotFound, `{"error": "Missing required parameter: 'model'."}`, true},
		{"ないものが前に来る 404", http.StatusNotFound, `{"error": "Does not exist: model ''"}`, true},
		{"正しくないモデルという後ろの言い方の 404", http.StatusNotFound, `{"error": "model '' is invalid"}`, true},
		{"モデルの文の後の別の文", http.StatusNotFound, `{"error": "No route for model. Not found"}`, false},
		{"モデルの語とコロンの後の not found", http.StatusNotFound, `{"error": "Model gateway: not found"}`, false},
		{"モデルの API がないという 404", http.StatusNotFound, `{"error": "Model endpoint not found"}`, false},
		{"パスに models を含む 404", http.StatusNotFound, `{"error": "route /api/models/chat not found"}`, false},
		{"別の文の not found", http.StatusNotFound, `{"error": "Model gateway is ready. Route /x not found"}`, false},
		{"model_not_found の文", http.StatusNotFound, `{"detail": "model_not_found: ''"}`, true},
		{"正しくないモデルという 404", http.StatusNotFound, `{"error": "invalid model ''"}`, true},
		{"名前の長いモデルがないという 404", http.StatusNotFound, `{"error": "model accounts/fireworks/models/llama-v3p1-405b-instruct not found"}`, true},
		{"loc が文字列のモデルが要るという 404", http.StatusNotFound, `{"detail": [{"loc": "body.model", "msg": "Field required"}]}`, true},
		{"検証のエラーの形のモデルが要るという 404", http.StatusNotFound, `{"detail": [{"loc": ["body", "model"], "msg": "Field required", "type": "missing"}]}`, true},
		{"Google の形のモデルがないという 404", http.StatusNotFound, `{"error": {"code": 404, "message": "models/ is not found for API version v1beta", "status": "NOT_FOUND"}}`, true},
		{"URL を含む 404", http.StatusNotFound, `{"status": 404, "error": "Not Found", "path": "/models-gw/v1/chat/completions"}`, false},
		{"相手が動いていない", http.StatusBadGateway, `bad gateway`, false},
		{"混んでいる", http.StatusTooManyRequests, `{"error": {"message": "rate limited"}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/models") {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}))
			cl, err := llm.New(llm.ProviderOpenAICompatible, url+"/v1", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = cl.Models(context.Background())
			if errors.Is(err, llm.ErrNoModelList) != c.noList || err == nil {
				t.Fatalf("%v", err)
			}
		})
	}
}

// Anthropic 互換で一覧の API がないゲートウェイと、一覧を読む権限のない OpenAI の鍵も、答えを作る API が使えれば
// ErrNoModelList(つながっている)とする。
func TestModelListUnavailable(t *testing.T) {
	const apiErr = `{"type": "error", "error": {"type": "x", "message": "x"}}`
	for _, c := range []struct {
		name, provider, suffix string
		listStatus, chatStatus int
		chatBody               string
		noList                 bool
	}{
		{"Anthropic 互換で一覧がない", "anthropic", "", http.StatusNotFound, http.StatusBadRequest, apiErr, true},
		{"Anthropic 互換で答えを作る API もない", "anthropic", "", http.StatusNotFound, http.StatusNotFound, apiErr, false},
		{"Anthropic 互換でモデルがないという 404", "anthropic", "", http.StatusNotFound, http.StatusNotFound,
			`{"type": "error", "error": {"type": "not_found_error", "message": "model: not found"}}`, true},
		{"Anthropic の形でない、モデルがないという 404", "anthropic", "", http.StatusNotFound, http.StatusNotFound, `{"detail": "model '' not found"}`, true},
		{"URL を含む 404", "anthropic", "/models-gw", http.StatusNotFound, http.StatusNotFound,
			`{"timestamp": "2026-01-01T00:00:00Z", "status": 404, "error": "Not Found", "path": "/models-gw/v1/messages"}`, false},
		{"Anthropic 互換でモデルが要るという 404", "anthropic", "", http.StatusNotFound, http.StatusNotFound,
			`{"type": "error", "error": {"type": "invalid_request_error", "message": "model is required"}}`, true},
		{"一覧の URL を勧める 404", "anthropic", "/models-gw", http.StatusNotFound, http.StatusNotFound, `{"error": {"message": "no handler; try /v1/models"}}`, false},
		{"OpenAI の一覧を読めない鍵", "openai", "/v1", http.StatusForbidden, http.StatusBadRequest, apiErr, true},
		{"OpenAI の使えない鍵", "openai", "/v1", http.StatusForbidden, http.StatusForbidden, apiErr, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasSuffix(r.URL.Path, "/models") {
					w.WriteHeader(c.listStatus)
					io.WriteString(w, apiErr)
					return
				}
				w.WriteHeader(c.chatStatus)
				io.WriteString(w, c.chatBody)
			}))
			cl, err := llm.New(c.provider, url+c.suffix, "k", nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = cl.Models(context.Background())
			if errors.Is(err, llm.ErrNoModelList) != c.noList || err == nil {
				t.Fatalf("%v", err)
			}
		})
	}
}

// ID を付けずにツールを呼ぶ OpenAI 互換のサーバーでも、呼び出しごとに違う ID を付ける(答えを呼び出しに結び付けるため)。
func TestToolCallsWithoutID(t *testing.T) {
	_, url := newRecorder(t, `{"id": "x", "object": "chat.completion", "created": 0, "model": "m", "choices": [{"index": 0, "finish_reason": "tool_calls",
		"message": {"role": "assistant", "content": "", "tool_calls": [{"type": "function", "function": {"name": "a", "arguments": "{}"}}, {"type": "function", "function": {"name": "b", "arguments": "{}"}}]}}]}`)
	cl, _ := llm.New(llm.ProviderOpenAICompatible, url, "", nil)
	res, err := cl.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "やって"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ToolCalls) != 2 || res.ToolCalls[0].ID == "" || res.ToolCalls[0].ID == res.ToolCalls[1].ID {
		t.Fatalf("%+v", res.ToolCalls)
	}
}

// OpenAI の形でないエラーの返事でも、エラーの文を見せる。
func TestCompatibleErrorText(t *testing.T) {
	for _, body := range []string{`{"error": "context is too long"}`, `{"detail": "context is too long"}`, `{"message": "context is too long"}`,
		`{"error": null, "message": "context is too long"}`, `{"error": {"code": 400}, "detail": "context is too long"}`,
		`{"statusCode": 400, "message": [null, "context is too long"], "error": "Bad Request"}`,
		`{"error": {"message": ["context is too long"]}}`, `{"error": {"message": "Bad Request"}, "detail": "context is too long"}`, `{"error": {"message": "Not Found"}, "detail": "context is too long"}`, `{"detail": [{"msg": "context is too long"}]}`, `{"status": 400, "error": "Bad Request", "message": "context is too long"}`} {
		url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, body)
		}))
		cl, err := llm.New(llm.ProviderOpenAICompatible, url+"/v1", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = cl.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "x"}}})
		if err == nil || !strings.Contains(err.Error(), "context is too long") {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

// error がオブジェクトでも文字列でもない返事でも、HTTP のステータスのエラーにする。
func TestCompatibleOddErrorBody(t *testing.T) {
	for _, body := range []string{`{"error": true, "reason": "x"}`, `{"error": ""}`, `{"error": 3}`, `{"error": "Bad Request"}`} {
		url := newServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, body)
		}))
		cl, err := llm.New(llm.ProviderOpenAICompatible, url+"/v1", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = cl.Chat(context.Background(), llm.Request{Model: "m", Messages: []llm.Message{{Role: "user", Text: "x"}}})
		if err == nil || !strings.HasSuffix(err.Error(), "400 Bad Request") {
			t.Fatalf("%s: %v", body, err)
		}
	}
}

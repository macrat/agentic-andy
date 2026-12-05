package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/fakeai"
	client "github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// Settings は設定の節 llm。
type Settings struct {
	Model     string              `json:"model,omitempty"`
	Providers map[string]Provider `json:"providers,omitempty"`
	Jev       Jev                 `json:"jev"`
}

type Provider = client.Provider

// server は fakeai を立て、最後に届いたリクエストのヘッダーを覚える。
type server struct {
	*httptest.Server
	mu   sync.Mutex
	last http.Header
}

func serve(t *testing.T, ai fakeai.AI) *server {
	s := &server{}
	h := ai.Handler()
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.last = r.Header.Clone()
		s.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *server) lastHeader() http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// target は fakeai に向けたプロバイダの設定と、API キーを送るヘッダー。
type target struct {
	provider Provider
	header   string
}

// key は、保管庫の api-key を API キーにする設定。
var key = op.Value{V: expr.Secret{Name: "api-key"}}

// providers は API の種類ごとの target。API キーは key。
func providers(s *server) map[string]target {
	return map[string]target{
		"anthropic": {Provider{Type: "anthropic", BaseURL: s.URL, APIKey: key}, "X-Api-Key"},
		"openai":    {Provider{Type: "openai", BaseURL: s.URL + "/v1", APIKey: key}, "Authorization"},
		"google":    {Provider{Type: "google", BaseURL: s.URL, APIKey: key}, "X-Goog-Api-Key"},
	}
}

func env(t *testing.T, settings Settings, keys map[string]string) *op.Env {
	t.Helper()
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	store := &secrets.Memory{}
	for origin, key := range keys {
		store.Set(context.Background(), origin, "api-key", key)
	}
	return &op.Env{Secrets: store, Settings: map[string]json.RawMessage{"llm": raw}}
}

// with は、モデル x/m を p で動かす設定。
func with(p Provider) Settings {
	return Settings{Model: "x/m", Providers: map[string]Provider{"x": p}}
}

var catalog = op.NewCatalog(Family)

// run は実行器と同じく、引数を確かめてから操作を動かし、エラーから秘密情報を伏せる。
func run(e *op.Env, name string, args map[string]any) (any, error) {
	spec, _ := catalog.Spec(name)
	if err := spec.CheckArgs(args); err != nil {
		return nil, err
	}
	c := &op.Call{Args: args, Env: e}
	v, err := spec.Run(context.Background(), c)
	if err != nil {
		err = e.Redact(err)
	}
	return v, err
}

func TestGenerateText(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{})
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			e := env(t, Settings{Providers: map[string]Provider{"x": p.provider}}, map[string]string{s.URL: "secret-key"})
			got, err := run(e, "llm", map[string]any{"prompt": "挨拶する", "input": map[string]any{"name": "A"}, "model": "x/m"})
			if err != nil || got != "挨拶する\n\n{\"name\":\"A\"}" {
				t.Errorf("got %q, %v", got, err)
			}
			if h := s.lastHeader().Get(p.header); !strings.Contains(h, "secret-key") {
				t.Errorf("%s = %q", p.header, h)
			}
		})
	}
}

func TestGenerateStructured(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{})
	sch := map[string]any{
		"type": "object", "required": []any{"urgent", "kind"},
		"properties": map[string]any{"urgent": map[string]any{"type": "boolean"}, "kind": map[string]any{"enum": []any{"a", "b"}}},
	}
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			e := env(t, with(p.provider), map[string]string{s.URL: "test-key"})
			got, err := run(e, "llm", map[string]any{"prompt": "急ぎか", "schema": sch})
			if want := map[string]any{"urgent": false, "kind": "a"}; err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("got %v, %v", got, err)
			}
		})
	}
}

func TestGenerateRejectsOutputNotMatchingSchema(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{Generate: func(string, map[string]any) any { return map[string]any{"n": "1"} }})
	e := env(t, with(Provider{Type: "openai", BaseURL: s.URL + "/v1"}), nil)
	sch := map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "number"}}}
	if _, err := run(e, "llm", map[string]any{"prompt": "数える", "schema": sch}); err == nil || !strings.Contains(err.Error(), "schema に合いません") {
		t.Errorf("err = %v", err)
	}
}

func TestGenerateFailsWhenTruncated(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{Truncate: true})
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			e := env(t, with(p.provider), map[string]string{s.URL: "test-key"})
			if _, err := run(e, "llm", map[string]any{"prompt": "長く書く"}); err == nil || !strings.Contains(err.Error(), "maxTokens") {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestGenerateKeyIsBoundToOrigin(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{})
	e := env(t, with(providers(s)["openai"].provider), map[string]string{"https://other.example": "test-key"})
	if _, err := run(e, "llm", map[string]any{"prompt": "p"}); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestGenerateSendsNoKeyWithoutSetting(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{})
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			p.provider.APIKey = op.Value{}
			e := env(t, with(p.provider), nil)
			_, err := run(e, "llm", map[string]any{"prompt": "p"})
			if name == "google" {
				if err == nil || !strings.Contains(err.Error(), "API キーが要ります") {
					t.Errorf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if h := s.lastHeader().Get(p.header); h != "" {
				t.Errorf("%s = %q", p.header, h)
			}
		})
	}
}

// SDK が環境変数から読むキーを、設定した接続先に送らない。
func TestGenerateIgnoresEnvironment(t *testing.T) {
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_ORG_ID", "OPENAI_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN",
		"ANTHROPIC_BASE_URL", "GOOGLE_API_KEY", "GOOGLE_GEMINI_BASE_URL", "GOOGLE_GENAI_API_VERSION"} {
		t.Setenv(name, "http://env.example/env-secret")
	}
	s := serve(t, fakeai.AI{})
	for name, p := range providers(s) {
		if name != "google" {
			p.provider.APIKey = op.Value{}
		}
		e := env(t, with(p.provider), map[string]string{s.URL: "test-key"})
		if _, err := run(e, "llm", map[string]any{"prompt": "p"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for k, v := range s.lastHeader() {
			if strings.Contains(strings.Join(v, ""), "env-secret") {
				t.Errorf("%s: %s = %v", name, k, v)
			}
		}
	}
}

func TestGenerateModelErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		settings    Settings
		model, want string
		schema      any
	}{
		{Settings{}, "", "既定のモデル", nil},
		{Settings{}, "nowhere/m", "プロバイダ nowhere がありません", nil},
		{Settings{Providers: map[string]Provider{"x": {Type: "openai", BaseURL: "http://127.0.0.1:1"}}}, "x/m", "JSON Schema として読めません", map[string]any{"type": 1}},
	} {
		args := map[string]any{"prompt": "p"}
		if tc.schema != nil {
			args["schema"] = tc.schema
		}
		if tc.model != "" {
			args["model"] = tc.model
		}
		if _, err := run(env(t, tc.settings, nil), "llm", args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v", tc.model, err)
		}
	}
}

func TestGenerateRedactsKeyInErrors(t *testing.T) {
	t.Parallel()
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"bad key `+r.Header.Get("X-Api-Key")+`"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(echo.Close)
	e := env(t, with(Provider{Type: "anthropic", BaseURL: echo.URL, APIKey: key}), map[string]string{echo.URL: "secret-key"})
	_, err := run(e, "llm", map[string]any{"prompt": "p"})
	if err == nil || strings.Contains(err.Error(), "secret-key") || !strings.Contains(err.Error(), "***") {
		t.Errorf("err = %v", err)
	}
}

func TestJev(t *testing.T) {
	t.Parallel()
	var asked []fakeai.Question
	var states []any
	var mu sync.Mutex
	s := serve(t, fakeai.AI{Decide: func(state any, key string, q fakeai.Question) any {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, q)
		states = append(states, state)
		switch q.Type {
		case "noul":
			return 0.25
		case "choice":
			return "account"
		}
		return 1
	}})
	e := env(t, Settings{Jev: Jev{BaseURL: s.URL + "/v1", APIKey: key}}, map[string]string{s.URL: "jev-key"})
	got, err := run(e, "jev", map[string]any{"state": 42.0, "questions": map[string]any{
		"is_bug": map[string]any{"type": "boolean", "instructions": "不具合か"},
		"team":   map[string]any{"type": "choice", "instructions": "担当", "criteria": map[string]any{"payments": "決済", "account": "アカウント"}},
		"level":  map[string]any{"type": "score", "instructions": "急ぎか", "criteria": []any{"低", "高"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"answers": map[string]any{
		"is_bug": map[string]any{"type": "boolean", "probability": 0.25},
		"team": map[string]any{"type": "choice", "choice": "account", "confidence": 1.0,
			"probabilities": map[string]any{"payments": 0.0, "account": 1.0}},
		"level": map[string]any{"type": "score", "score": 1.0, "confidence": 1.0,
			"probabilities": map[string]any{"0": 0.0, "1": 1.0}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	for _, q := range asked {
		if q.Type == "boolean" {
			t.Errorf("boolean が noul になっていません")
		}
	}
	if states[0] != "42" {
		t.Errorf("state = %#v", states[0])
	}
	if h := s.lastHeader().Get("Authorization"); h != "Bearer jev-key" {
		t.Errorf("Authorization = %q", h)
	}
}

func TestJevErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		want    string
	}{
		{"status", func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"detail":"bad question"}`, http.StatusUnprocessableEntity)
		}, "422 Unprocessable Entity を返しました: {\"detail\":\"bad question\"}"},
		{"missing answer", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"answers":{}}`)
		}, "問い ok に答えませんでした"},
		{"broken", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `not json`)
		}, "読めません"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(tc.handler)
			t.Cleanup(s.Close)
			e := env(t, Settings{Jev: Jev{BaseURL: s.URL}}, nil)
			_, err := run(e, "jev", map[string]any{"state": "s", "questions": map[string]any{
				"ok": map[string]any{"type": "boolean", "instructions": "良いか"}}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestSettingsSchema(t *testing.T) {
	t.Parallel()
	for raw, ok := range map[string]bool{
		`{"model":"local/qwen3:8b","providers":{"local":{"type":"openai","baseURL":"http://localhost:11434/v1","maxTokens":4096}},` +
			`"jev":{"baseURL":"https://openrouter.ai/api/v1","model":"typesafe/jev-1.13","apiKey":{"$secret":"openrouter"}}}`: true,
		`{"providers":{"anthropic":{"type":"anthropic","apiKey":{"$secret":"anthropic"}}}}`: true,
		`{"providers":{"anthropic":{"type":"anthropic","apiKey":"sk-plain"}}}`:              false,
		`{}`: true,
		`{"providers":{"local":{"baseURL":"http://localhost:11434/v1"}}}`:       false,
		`{"providers":{"local":{"type":"ollama"}}}`:                             false,
		`{"providers":{"Local":{"type":"openai"}}}`:                             false,
		`{"providers":{"local":{"type":"openai","baseURL":"localhost:11434"}}}`: false,
		`{"model":"claude"}`: false,
		`{"apiKey":"x"}`:     false,
	} {
		if errs := catalog.CheckSettings(map[string]json.RawMessage{"llm": json.RawMessage(raw)}); (len(errs) == 0) != ok {
			t.Errorf("%s: %v", raw, errs)
		}
	}
}

// スキャンした PDF や画像は、文字を取り出さずにそのまま LLM に見せる。
func TestGenerateWithFiles(t *testing.T) {
	t.Parallel()
	s := serve(t, fakeai.AI{})
	dir := t.TempDir()
	pdf := []byte("%PDF-1.4 scanned")
	png := []byte("\x89PNG\r\n\x1a\nimage")
	if err := os.WriteFile(filepath.Join(dir, "scan.pdf"), pdf, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "photo.PNG"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			e := env(t, with(p.provider), map[string]string{s.URL: "k"})
			e.Workdir = root
			got, err := run(e, "llm", map[string]any{"prompt": "読んで", "files": []any{"scan.pdf", "photo.PNG"}})
			want := fakeai.Attachment("application/pdf", len(pdf)) + "\n" + fakeai.Attachment("image/png", len(png)) + "\n読んで"
			if err != nil || got != want {
				t.Errorf("got %q, %v\nwant %q", got, err, want)
			}
			if _, err := run(e, "llm", map[string]any{"prompt": "読んで", "files": []any{"note.txt"}}); err == nil || !strings.Contains(err.Error(), "PDF と画像") {
				t.Errorf("テキストのファイル: %v", err)
			}
			if _, err := run(e, "llm", map[string]any{"prompt": "読んで", "files": []any{"../x.pdf"}}); err == nil {
				t.Error("作業フォルダの外を読みました")
			}
		})
	}
}

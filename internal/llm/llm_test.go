package llm

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
)

func serve(t *testing.T, ai fakeai.AI) *httptest.Server {
	s := httptest.NewServer(ai.Handler())
	t.Cleanup(s.Close)
	return s
}

// providers は fakeai に向けた API の種類ごとの接続先。API キーは保管庫の api-key。
func providers(s *httptest.Server) map[string]Provider {
	key := op.Value{V: expr.Secret{Name: "api-key"}}
	return map[string]Provider{
		"anthropic": {Type: "anthropic", BaseURL: s.URL, APIKey: key},
		"openai":    {Type: "openai", BaseURL: s.URL + "/v1", APIKey: key},
		"google":    {Type: "google", BaseURL: s.URL, APIKey: key},
	}
}

// agent は、既定のモデルを p で動かすエージェント。keys はオリジンごとの API キー。
func agent(t *testing.T, p Provider, keys map[string]string) Agent {
	t.Helper()
	raw, err := json.Marshal(Settings{Model: "x/m", Providers: map[string]Provider{"x": p}})
	if err != nil {
		t.Fatal(err)
	}
	store := &secrets.Memory{}
	for origin, key := range keys {
		store.Set(context.Background(), origin, "api-key", key)
	}
	return Agent{Settings: map[string]json.RawMessage{Section: raw}, Secrets: store}
}

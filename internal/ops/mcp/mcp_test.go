package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// テストの実行ファイルを、環境変数 MCP_TEST_SERVER に応じて MCP サーバーとして動かす。
func TestMain(m *testing.M) {
	switch os.Getenv("MCP_TEST_SERVER") {
	case "stdio":
		err := testServer(func(*sdk.CallToolRequest) string { return os.Getenv("TOKEN") }).Run(context.Background(), &sdk.StdioTransport{})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "die":
		fmt.Fprintln(os.Stderr, "起動に失敗しました")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// testServer のツールは、token で受け取った秘密情報を返したり、エラーに含めたりする。
func testServer(token func(*sdk.CallToolRequest) string) *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "test"}, nil)
	object := map[string]any{"type": "object"}
	s.AddTool(&sdk.Tool{Name: "echo", InputSchema: object}, func(_ context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		var args any
		if err := json.Unmarshal(r.Params.Arguments, &args); err != nil {
			return nil, err
		}
		cwd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		return &sdk.CallToolResult{
			Content:           []sdk.Content{&sdk.TextContent{Text: "ok"}},
			StructuredContent: map[string]any{"args": args, "token": token(r), "pid": os.Getpid(), "cwd": cwd},
		}, nil
	})
	s.AddTool(&sdk.Tool{Name: "text", InputSchema: object}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "こんにちは"}}}, nil
	})
	s.AddTool(&sdk.Tool{Name: "fail", InputSchema: object}, func(_ context.Context, r *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: "失敗しました: " + token(r)}}}, nil
	})
	return s
}

type harness struct {
	t   *testing.T
	env *op.Env
}

func newHarness(t *testing.T, servers map[string]any) *harness {
	t.Helper()
	store := &secrets.Memory{}
	if err := store.Set(context.Background(), "https://api.example", "token", "s3cret"); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(servers)
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := &op.Env{Workdir: root, Secrets: store, Settings: map[string]json.RawMessage{"mcp": raw}}
	t.Cleanup(func() {
		if err := errors.Join(env.Close(), root.Close()); err != nil {
			t.Error(err)
		}
	})
	return &harness{t: t, env: env}
}

// call は実行器と同じく、エラーから秘密情報を伏せて返す。
func (h *harness) call(args map[string]any) (any, error) {
	h.t.Helper()
	v, err := Family.Specs[0].Run(context.Background(), &op.Call{Args: args, Env: h.env})
	if err != nil {
		return nil, h.env.Redact(err)
	}
	return v, nil
}

// stdio は、このテストの実行ファイルを mode のサーバーとして起動する設定。env は環境変数に足す。
func stdio(mode, origin string, env map[string]any) map[string]any {
	vars := map[string]any{"MCP_TEST_SERVER": mode}
	for k, v := range env {
		vars[k] = v
	}
	s := map[string]any{"command": os.Args[0], "env": vars}
	if origin != "" {
		s["origin"] = origin
	}
	return s
}

func TestStdio(t *testing.T) {
	t.Parallel()
	h := newHarness(t, map[string]any{"test": stdio("stdio", "https://api.example", map[string]any{"TOKEN": map[string]any{"$secret": "token"}})})

	first, err := h.call(map[string]any{"server": "test", "tool": "echo", "args": map[string]any{"n": 1.0}})
	if err != nil {
		t.Fatal(err)
	}
	got := first.(map[string]any)
	if want := map[string]any{"n": 1.0}; !reflect.DeepEqual(got["args"], want) {
		t.Errorf("args = %v, want %v", got["args"], want)
	}
	// macOS の一時フォルダはリンクを通るので、たどった先で比べる
	cwd, _ := filepath.EvalSymlinks(got["cwd"].(string))
	if want, _ := filepath.EvalSymlinks(h.env.Workdir.Name()); cwd != want {
		t.Errorf("cwd = %v, want the workdir %s", got["cwd"], want)
	}
	if got["token"] != "s3cret" {
		t.Errorf("token = %v", got["token"])
	}

	second, err := h.call(map[string]any{"server": "test", "tool": "echo"})
	if err != nil {
		t.Fatal(err)
	}
	if pid := second.(map[string]any)["pid"]; pid != got["pid"] {
		t.Errorf("サーバーを使い回していません: pid %v, %v", got["pid"], pid)
	}

	text, err := h.call(map[string]any{"server": "test", "tool": "text"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []any{map[string]any{"type": "text", "text": "こんにちは"}}; !reflect.DeepEqual(text, want) {
		t.Errorf("content = %#v, want %#v", text, want)
	}

	// つないだときに引いた秘密情報は、後の呼び出しのエラーからも伏せる。
	_, err = h.call(map[string]any{"server": "test", "tool": "fail"})
	if err == nil || err.Error() != "失敗しました: ***" {
		t.Errorf("err = %v", err)
	}
}

func TestHTTP(t *testing.T) {
	t.Parallel()
	server := testServer(func(r *sdk.CallToolRequest) string { return r.Extra.Header.Get("Authorization") })
	ts := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	t.Cleanup(ts.Close)
	h := newHarness(t, map[string]any{"web": map[string]any{
		"url":     ts.URL,
		"headers": map[string]any{"Authorization": map[string]any{"$secret": "token"}},
	}})
	// 秘密情報は URL のオリジン(ポートを含む)で引く。
	if err := h.env.Secrets.Set(context.Background(), ts.URL, "token", "Bearer web"); err != nil {
		t.Fatal(err)
	}
	v, err := h.call(map[string]any{"server": "web", "tool": "echo"})
	if err != nil {
		t.Fatal(err)
	}
	if token := v.(map[string]any)["token"]; token != "Bearer web" {
		t.Errorf("token = %v", token)
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	token := map[string]any{"TOKEN": map[string]any{"$secret": "token"}}
	h := newHarness(t, map[string]any{
		"die":      stdio("die", "", nil),
		"noorigin": stdio("stdio", "", token),
		"missing":  stdio("stdio", "https://other.example", token),
	})
	for _, tt := range []struct{ server, want string }{
		{"nope", "未設定の MCP サーバーです: nope"},
		{"die", "起動に失敗しました"},
		{"noorigin", "オリジンがありません"},
		{"missing", secrets.ErrNotFound.Error()},
	} {
		_, err := h.call(map[string]any{"server": tt.server, "tool": "echo"})
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.server, err, tt.want)
		}
	}
}

func TestSettingsSchema(t *testing.T) {
	t.Parallel()
	catalog := op.NewCatalog(Family)
	secret := map[string]any{"$secret": "token"}
	for _, tt := range []struct {
		name    string
		servers map[string]any
		ok      bool
	}{
		{"コマンド", map[string]any{"a": map[string]any{"command": "x", "args": []any{"-v"}, "origin": "https://a.example", "env": map[string]any{"A": "1", "B": secret}}}, true},
		{"URL", map[string]any{"a": map[string]any{"url": "https://a.example/mcp", "headers": map[string]any{"Authorization": secret}}}, true},
		{"名前に /", map[string]any{"a/b": map[string]any{"command": "x"}}, false},
		{"両方", map[string]any{"a": map[string]any{"command": "x", "url": "https://a.example"}}, false},
		{"どちらもない", map[string]any{"a": map[string]any{}}, false},
		{"http でない URL", map[string]any{"a": map[string]any{"url": "file:///x"}}, false},
		{"秘密情報の名前が空", map[string]any{"a": map[string]any{"url": "https://a.example", "headers": map[string]any{"X": map[string]any{"$secret": ""}}}}, false},
		{"知らない項目", map[string]any{"a": map[string]any{"command": "x", "cwd": "/"}}, false},
	} {
		raw, _ := json.Marshal(tt.servers)
		errs := catalog.CheckSettings(map[string]json.RawMessage{"mcp": raw})
		if (len(errs) == 0) != tt.ok {
			t.Errorf("%s: errs = %v", tt.name, errs)
		}
	}
}

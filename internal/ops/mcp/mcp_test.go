package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/ops/mcp"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

// TestMain は、環境変数があればテストの代わりに MCP サーバーとして動く(標準入出力のサーバーのテストで使う)。
func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_MCP_SERVER") == "1" {
		if err := testServer().Run(context.Background(), &sdk.StdioTransport{}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type addIn struct {
	A float64 `json:"a"`
	B float64 `json:"b"`
}

type addOut struct {
	Sum float64 `json:"sum"`
}

type textIn struct {
	Text string `json:"text"`
}

// testServer はテスト用の MCP サーバー。count は呼ばれた回数を返すので、接続を使い回したかを確かめられる。
func testServer() *sdk.Server {
	s := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "add", Description: "足し算"},
		func(ctx context.Context, req *sdk.CallToolRequest, in addIn) (*sdk.CallToolResult, addOut, error) {
			return nil, addOut{Sum: in.A + in.B}, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "echo", Description: "そのまま返す"},
		func(ctx context.Context, req *sdk.CallToolRequest, in textIn) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}, &sdk.TextContent{Text: "!"}}}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "echo_json", Description: "そのまま 1 つの文字として返す"},
		func(ctx context.Context, req *sdk.CallToolRequest, in textIn) (*sdk.CallToolResult, any, error) {
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: in.Text}}}, nil, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "fail", Description: "必ず失敗する"},
		func(ctx context.Context, req *sdk.CallToolRequest, in textIn) (*sdk.CallToolResult, any, error) {
			return nil, nil, errors.New("だめでした: " + in.Text)
		})
	var count atomic.Int64
	sdk.AddTool(s, &sdk.Tool{Name: "count", Description: "呼ばれた回数"},
		func(ctx context.Context, req *sdk.CallToolRequest, in struct{}) (*sdk.CallToolResult, addOut, error) {
			return nil, addOut{Sum: float64(count.Add(1))}, nil
		})
	sdk.AddTool(s, &sdk.Tool{Name: "cwd", Description: "作業フォルダ"},
		func(ctx context.Context, req *sdk.CallToolRequest, in struct{}) (*sdk.CallToolResult, any, error) {
			wd, err := os.Getwd()
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: wd}}}, nil, err
		})
	return s
}

func catalog() engine.Catalog { return engine.Catalog{}.Add(core.Ops()...).Add(mcp.Ops()...) }

// stdioScenario は、このテストのプログラム自身を MCP サーバーとして起動するシナリオを作る。
func stdioScenario(t *testing.T, body string) *scenario.Scenario {
	t.Helper()
	t.Setenv("GO_WANT_MCP_SERVER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd, _ := json.Marshal([]string{exe, "-test.run=^$"})
	return testutil.Parse(t, `{"mcp": {"local": {"command": `+string(cmd)+`}}, `+body+`}`)
}

func TestStdio(t *testing.T) {
	s := stdioScenario(t, `"steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "local", "tool": "add"}, "with": {"arguments": "{a: 1, b: 2}"}, "as": "sum"},
		{"id": "e", "op": "mcp.call", "args": {"server": "local", "tool": "echo", "arguments": {"text": "hello"}}, "as": "echo"},
		{"id": "c1", "op": "mcp.call", "args": {"server": "local", "tool": "count"}},
		{"id": "c2", "op": "mcp.call", "args": {"server": "local", "tool": "count"}, "as": "count"},
		{"id": "w", "op": "mcp.call", "args": {"server": "local", "tool": "cwd"}, "as": "cwd"}
	], "output": "{sum: $sum, echo: $echo, count: $count.sum, cwd: $cwd}"`)
	m, j := testutil.Machine(t, s, catalog(), testutil.NewServices())
	out := m.Run(context.Background())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	o := out.Output.(map[string]any)
	if !reflect.DeepEqual(o["sum"], map[string]any{"sum": 3.0}) {
		t.Errorf("sum: %#v", o["sum"])
	}
	if o["echo"] != "hello\n!" {
		t.Errorf("echo: %#v", o["echo"])
	}
	if o["count"] != 2.0 {
		t.Errorf("接続を使い回していません: count = %#v", o["count"])
	}
	if o["cwd"] != m.Env.WorkDir {
		t.Errorf("作業フォルダが違います: %#v, want %q", o["cwd"], m.Env.WorkDir)
	}
	sent := 0
	for _, e := range j.Events {
		if e.Kind == "sent" {
			sent++
			if d := e.Data.(map[string]string)["dest"]; d != "mcp:local" {
				t.Errorf("送り先: %q", d)
			}
		}
	}
	if sent != 5 {
		t.Errorf("送ったものの記録が %d 件です", sent)
	}
}

// schema を書くと、結果をその型として静的チェックし、実行では結果が合うかを確かめる。文字列の結果は JSON として読む。
func TestCallWithSchema(t *testing.T) {
	const sum = `{"type": "object", "properties": {"sum": {"type": "number"}}, "required": ["sum"]}`
	s := stdioScenario(t, `"steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "local", "tool": "add", "arguments": {"a": 1, "b": 2}, "schema": `+sum+`}, "as": "r"},
		{"id": "j", "op": "mcp.call", "args": {"server": "local", "tool": "echo_json", "schema": {"type": "object"}}, "as": "j"}
	], "output": "$r.sum + 1"`)
	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if !r.OK() || r.Output.String() != "number" {
		t.Fatalf("結果の型: %q %v", r.Output, r.Err())
	}

	ok := stdioScenario(t, `"steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "local", "tool": "add", "arguments": {"a": 1, "b": 2}, "schema": `+sum+`}, "as": "r"},
		{"id": "e", "op": "mcp.call", "args": {"server": "local", "tool": "echo", "arguments": {"text": "{\"x\": 1}"},
			"schema": {"type": "array"}}, "as": "e"}
	], "output": "$r.sum"`)
	out, _ := testutil.Run(t, ok, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "e" || !strings.Contains(out.Error, "ツールの結果が schema に合いません") {
		t.Fatalf("schema に合わない結果で失敗しません: %+v", out)
	}

	parsed := stdioScenario(t, `"steps": [
		{"id": "e", "op": "mcp.call", "args": {"server": "local", "tool": "echo_json", "arguments": {"text": "{\"x\": 1}"},
			"schema": {"type": "object", "properties": {"x": {"type": "number"}}}}, "as": "e"}
	], "output": "$e.x"`)
	if out, _ := testutil.Run(t, parsed, catalog(), testutil.NewServices()); out.Status != engine.Succeeded || out.Output != 1.0 {
		t.Fatalf("文字列の結果を JSON として読みません: %+v", out)
	}

	bad := stdioScenario(t, `"steps": [{"id": "a", "op": "mcp.call", "args": {"server": "local", "tool": "add", "schema": {"type": 5}}}]`)
	if r := scenario.Check(bad, catalog(), scenario.CheckOptions{}); r.OK() || !strings.Contains(r.Err().Error(), "schema を読めません") {
		t.Fatalf("読めない schema を通します: %v", r.Err())
	}
}

func TestToolError(t *testing.T) {
	s := stdioScenario(t, `"steps": [
		{"id": "f", "op": "mcp.call", "args": {"server": "local", "tool": "fail", "arguments": {"text": "x"}}}
	]`)
	out, _ := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "f" || !strings.Contains(out.Error, "だめでした: x") {
		t.Fatalf("%+v", out)
	}
}

// mcp.tools はツールの名前・説明・引数と結果の形を返し、一覧を読んだことを送ったものとして記録する。
func TestListTools(t *testing.T) {
	s := stdioScenario(t, `"steps": [{"id": "l", "op": "mcp.tools", "args": {"server": "local"}, "as": "list"}], "output": "$list"`)
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	byName := map[string]map[string]any{}
	for _, tl := range out.Output.([]any) {
		m := tl.(map[string]any)
		byName[m["name"].(string)] = m
	}
	add, ok := byName["add"]
	if !ok || add["description"] != "足し算" {
		t.Fatalf("%#v", out.Output)
	}
	if props, _ := add["inputSchema"].(map[string]any)["properties"].(map[string]any); props["a"] == nil {
		t.Errorf("入力の形: %#v", add["inputSchema"])
	}
	if props, _ := add["outputSchema"].(map[string]any)["properties"].(map[string]any); props["sum"] == nil {
		t.Errorf("結果の形: %#v", add["outputSchema"])
	}
	if echo := byName["echo"]; echo["outputSchema"] != nil {
		t.Errorf("結果の形を持たないツールに outputSchema があります: %#v", echo["outputSchema"])
	}
	if !slices.ContainsFunc(j.Events, func(e engine.Event) bool { return e.Kind == engine.EventSent && e.Step == "l" }) {
		t.Errorf("一覧を読んだことを記録しません: %v", j.Events)
	}
}

// httpServer は、決まったトークンを持つリクエストだけを受け付ける MCP サーバー。
func httpServer(t *testing.T, token string) (*httptest.Server, *[]string) {
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return testServer() }, nil)
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestHTTP(t *testing.T) {
	srv, got := httpServer(t, "tok")
	s := testutil.Parse(t, `{"mcp": {"remote": {"url": "`+srv.URL+`/mcp", "secret": "key"}}, "steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "remote", "tool": "add", "arguments": {"a": 2, "b": 5}}, "as": "r"}
	], "output": "$r.sum"}`)

	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if want := []scenario.SecretUse{{Origin: srv.URL, Name: "key"}}; !reflect.DeepEqual(r.Secrets, want) {
		t.Errorf("秘密情報: %#v", r.Secrets)
	}
	if len(r.Sends) != 1 || r.Sends[0].Dest != "mcp:remote" {
		t.Errorf("送り先: %#v", r.Sends)
	}

	svc := testutil.NewServices()
	svc.Secrets[srv.URL+" key"] = "tok"
	out, _ := testutil.Run(t, s, catalog(), svc)
	if out.Status != engine.Succeeded || out.Output != 7.0 {
		t.Fatalf("%+v", out)
	}
	if len(*got) == 0 {
		t.Fatal("リクエストが届いていません")
	}
	for _, a := range *got {
		if a != "Bearer tok" {
			t.Errorf("Authorization: %q", a)
		}
	}
}

func TestHTTPMissingSecret(t *testing.T) {
	srv, got := httpServer(t, "tok")
	s := testutil.Parse(t, `{"mcp": {"remote": {"url": "`+srv.URL+`", "secret": "key"}}, "steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "remote", "tool": "add", "arguments": {"a": 1, "b": 1}}}
	]}`)
	out, _ := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "a" || !strings.Contains(out.Error, "秘密情報") {
		t.Fatalf("%+v", out)
	}
	if len(*got) != 0 {
		t.Errorf("秘密情報がないのに送っています: %q", *got)
	}
}

func TestBearerOnlySameOrigin(t *testing.T) {
	var other []string
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = append(other, r.Header.Get("Authorization"))
	}))
	defer otherSrv.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, otherSrv.URL+"/mcp", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	s := testutil.Parse(t, `{"mcp": {"remote": {"url": "`+redirect.URL+`", "secret": "key"}}, "steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "remote", "tool": "add"}}
	]}`)
	svc := testutil.NewServices()
	svc.Secrets[redirect.URL+" key"] = "tok"
	out, _ := testutil.Run(t, s, catalog(), svc)
	if out.Status != engine.Failed || !strings.Contains(out.Error, "別のオリジン") {
		t.Fatalf("%+v", out)
	}
	if len(other) != 0 {
		t.Errorf("別のオリジンへ転送されました: %q", other)
	}
}

func TestCheckUndefinedServer(t *testing.T) {
	s := testutil.Parse(t, `{"steps": [
		{"id": "a", "op": "mcp.call", "args": {"server": "nope", "tool": "add"}}
	]}`)
	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if r.OK() || !strings.Contains(r.Err().Error(), "nope") {
		t.Fatalf("%+v", r)
	}
}

func TestToolsOperation(t *testing.T) {
	s := stdioScenario(t, `"steps": [{"id": "t", "op": "mcp.tools", "args": {"server": "local"}, "as": "tools"}],
		"output": "[$tools[].name] | sort"`)
	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if !r.OK() || len(r.Sends) != 1 || r.Sends[0].Dest != "mcp:local" {
		t.Fatalf("ツールの一覧を読むことが MCP サーバーとつながることとして出ない: %+v", r)
	}
	out, _ := testutil.Run(t, s, catalog(), testutil.NewServices())
	names, _ := out.Output.([]any)
	if out.Status != engine.Succeeded || len(names) == 0 || names[0] != "add" {
		t.Fatalf("%+v", out)
	}
}

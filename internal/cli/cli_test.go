package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/instance"
	"github.com/macrat/agentic-andy/internal/secret"
)

type cliResult struct {
	code     int
	out, err string
}

func andy(t *testing.T, dir, stdin string, args ...string) cliResult {
	t.Helper()
	var out, errb bytes.Buffer
	code := Run(context.Background(), append([]string{"-data", dir}, args...), IO{In: strings.NewReader(stdin), Out: &out, Err: &errb})
	return cliResult{code, out.String(), errb.String()}
}

func write(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const taskFile = `{"title": "記録", "description": "d", "triggers": [{"type": "schedule", "cron": "0 9 * * *"}],
	"scenario": {"steps": [{"id": "s", "op": "store.set", "args": {"key": "k"}, "with": {"value": "1"}, "limit": {"max": 3, "per": "day"}}]}}`

func TestTaskCommands(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	f := write(t, "task.json", taskFile)
	if r := andy(t, dir, "n\n", "task", "add", f); r.code == 0 || !strings.Contains(r.err, "データストア") || !strings.Contains(r.err, "1 日 に 3 回まで") {
		t.Fatalf("確認で読むもの・送るものを示さない: %+v", r)
	}
	r := andy(t, dir, "y\n", "task", "add", f)
	if r.code != 0 {
		t.Fatal(r)
	}
	var task struct{ ID string }
	json.Unmarshal([]byte(r.out), &task)
	if r := andy(t, dir, "", "task", "update", "-y", task.ID, f); r.code != 0 {
		t.Fatal(r)
	}
	r = andy(t, dir, "", "task", "get", task.ID)
	var view app.TaskView
	if err := json.Unmarshal([]byte(r.out), &view); err != nil || view.Task.ActiveVersion != 2 {
		t.Fatal("人の変更がすぐ有効にならない", r)
	}
	if r := andy(t, dir, "", "task", "disable", task.ID); r.code != 0 {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "task", "runs", task.ID); r.code != 0 || strings.TrimSpace(r.out) != "[]" {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "task", "delete", task.ID); r.code != 0 {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "task", "list"); strings.TrimSpace(r.out) != "[]" {
		t.Fatal(r)
	}
}

func TestCheckAndRun(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	bad := write(t, "bad.json", `{"steps": [{"id": "a", "op": "nope"}]}`)
	if r := andy(t, dir, "", "check", bad); r.code != 1 || !strings.Contains(r.out, "nope") {
		t.Fatal(r)
	}
	good := write(t, "good.json", `{"steps": [{"id": "a", "set": {"x": "1 + 1"}}], "output": "$x"}`)
	if r := andy(t, dir, "", "check", good); r.code != 0 || !strings.Contains(r.out, `"output": "number"`) {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "run", good); r.code != 0 || strings.TrimSpace(r.out) != "2" {
		t.Fatal(r)
	}
	failing := write(t, "f.json", `{"steps": [{"id": "a", "fail": "\"x\""}]}`)
	if r := andy(t, dir, "", "run", failing); r.code != 1 || !strings.Contains(r.err, "ステップ a") {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "nope"); r.code != 2 {
		t.Fatal(r)
	}
}

func TestSecretCommands(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	if r := andy(t, dir, "pw\n", "secret", "add", "https://example.com", "password"); r.code != 0 {
		t.Fatal(r)
	}
	if r := andy(t, dir, "pw\n", "secret", "add", "https://example.com", "password"); r.code == 0 {
		t.Fatal("同じものを二度追加できる")
	}
	if r := andy(t, dir, "", "secret", "update", "https://example.com", "none"); r.code == 0 {
		t.Fatal("ないものを変更できる")
	}
	r := andy(t, dir, "", "secret", "list")
	if !strings.Contains(r.out, `"name": "password"`) {
		t.Fatal(r)
	}
	if strings.Contains(r.out, `"pw"`) {
		t.Fatal("一覧に値が出る", r.out)
	}
	if r := andy(t, dir, "", "secret", "delete", "https://example.com", "password"); r.code != 0 {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "secret", "updte"); r.code == 0 || !strings.Contains(r.err, "secret updte はありません") {
		t.Fatal(r)
	}
}

// serve は、標準入力がなくても(MCP の接続が閉じても)、止められるまで動き続ける。
func TestServeKeepsRunningWithoutStdin(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int)
	go func() {
		var out, errb bytes.Buffer
		done <- Run(ctx, []string{"-data", dir, "serve"}, IO{In: strings.NewReader(""), Out: &out, Err: &errb})
	}()
	select {
	case code := <-done:
		t.Fatalf("標準入力が閉じたら終わりました: %d", code)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("終了コード %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("止めても終わりません")
	}
}

func TestDoubleLaunch(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	unlock, err := instance.Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if r := andy(t, dir, "", "task", "list"); r.code != 1 || !strings.Contains(r.err, "すでに起動") {
		t.Fatal(r)
	}
}

func TestMCPServer(t *testing.T) {
	a, err := app.Open(app.Options{DataDir: t.TempDir(), Secrets: &secret.Memory{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	go NewMCPServer(a).Run(ctx, st)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	call := func(name string, args any) (string, bool) {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}
	var task map[string]any
	json.Unmarshal([]byte(taskFile), &task)
	out, isErr := call("task_add", task)
	if isErr || !strings.Contains(out, `"activeVersion": 1`) {
		t.Fatal(out)
	}
	if out, _ := call("task_list", map[string]any{}); !strings.Contains(out, "記録") {
		t.Fatal(out)
	}
	if out, isErr := call("run_scenario", map[string]any{"scenario": map[string]any{"steps": []any{}, "output": "3"}}); isErr || !strings.Contains(out, `"output": 3`) {
		t.Fatal(out)
	}
	call("secret_set", map[string]any{"origin": "https://example.com", "name": "pw", "value": "hidden-value"})
	if out, _ := call("secret_list", map[string]any{}); strings.Contains(out, "hidden-value") || !strings.Contains(out, "pw") {
		t.Fatal(out)
	}
	if out, isErr := call("check_scenario", map[string]any{"scenario": map[string]any{"steps": []any{map[string]any{"id": "a", "op": "x"}}}}); isErr || !strings.Contains(out, "errors") {
		t.Fatal(out)
	}
}

// serve は、つないでいた MCP のクライアントが閉じたら終わる。
func TestServeEndsWhenTheClientCloses(t *testing.T) {
	keyringMock(t)
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
`
	done := make(chan int)
	go func() {
		var out, errb bytes.Buffer
		done <- Run(context.Background(), []string{"-data", t.TempDir(), "serve"}, IO{In: strings.NewReader(in), Out: &out, Err: &errb})
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("終了コード %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("クライアントが閉じても終わりません")
	}
}

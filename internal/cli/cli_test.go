package cli

import (
	"bytes"
	"context"
	"encoding/json"
	goio "io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	// タスクのファイルは実行せず、登録するよう示す。エクスポートしたファイルも確かめられる。
	task := write(t, "task.json", `{"format": "agentic-andy-task", "title": "t", "scenario": {"steps": [{"id": "a", "set": {"x": "1 + 1"}}], "output": "$x"}}`)
	if r := andy(t, dir, "", "run", task); r.code != 2 || !strings.Contains(r.err, "task add") {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "check", task); r.code != 0 {
		t.Fatal(r)
	}
	// 書き間違えた項目を黙って捨てない。
	typo := write(t, "typo.json", `{"title": "t", "trigers": [], "scenario": {"steps": [{"id": "a", "set": {"x": "1"}}]}}`)
	if r := andy(t, dir, "", "check", typo); r.code != 1 || !strings.Contains(r.err, "trigers") {
		t.Fatal(r)
	}
	// タイトルのないタスクは、check でも断り、task add は確認を出す前に断る。
	untitled := write(t, "untitled.json", `{"scenario": {"steps": [{"id": "a", "set": {"x": "1"}}]}}`)
	if r := andy(t, dir, "", "check", untitled); r.code != 1 || !strings.Contains(r.err, "title") {
		t.Fatal(r)
	}
	if r := andy(t, dir, "", "run", untitled); r.code != 2 || !strings.Contains(r.err, "task add") {
		t.Fatal(r)
	}
	other := write(t, "other.json", `{"format": "other-tool", "title": "t", "scenario": {"steps": [{"id": "a", "set": {"x": "1"}}]}}`)
	if r := andy(t, dir, "", "check", other); r.code != 1 || !strings.Contains(r.err, "other-tool") {
		t.Fatal(r)
	}
	if r := andy(t, dir, "y\n", "task", "add", untitled); r.code != 1 || strings.Contains(r.err, "保存しますか") {
		t.Fatal(r)
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}} {
		var out, errb bytes.Buffer
		if code := Run(context.Background(), args, IO{In: strings.NewReader(""), Out: &out, Err: &errb}); code != 0 || !strings.Contains(out.String(), "使い方") {
			t.Fatalf("%v: %d %q %q", args, code, out.String(), errb.String())
		}
	}
	var out, errb bytes.Buffer
	if code := Run(context.Background(), []string{"-x"}, IO{In: strings.NewReader(""), Out: &out, Err: &errb}); code != 2 || !strings.Contains(errb.String(), "使い方") {
		t.Fatalf("%d %q", code, errb.String())
	}
}

// 確認に答える前に止められたら、答えを待たずに終わる。
func TestPromptIsCanceled(t *testing.T) {
	keyringMock(t)
	dir := t.TempDir()
	f := write(t, "task.json", taskFile)
	ctx, cancel := context.WithCancel(context.Background())
	r, w, _ := os.Pipe()
	defer w.Close()
	errb := &syncBuffer{}
	done := make(chan int)
	go func() {
		done <- Run(ctx, []string{"-data", dir, "task", "add", f}, IO{In: r, Out: &bytes.Buffer{}, Err: errb})
	}()
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(errb.String(), "保存しますか"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("確認を出しません: ", errb.String())
		}
	}
	cancel()
	select {
	case code := <-done:
		if code != 1 || !strings.Contains(errb.String(), "中止しました") {
			t.Fatal(code, errb.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("止めても答えを待ち続けます")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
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
	// 空の入力は保存しない。
	if r := andy(t, dir, "", "secret", "add", "https://example.com", "other"); r.code != 1 || !strings.Contains(r.err, "入力がありません") {
		t.Fatal(r)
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

// serve は、標準入力が /dev/null・閉じたもの・ないときは止められるまで動き続け、パイプなら、何も来ないまま閉じても終わる
// (MCP のクライアントが何も送らずに落ちても、残り続けない)。
func TestServeStdinKinds(t *testing.T) {
	keyringMock(t)
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	pw.Close()
	for _, c := range []struct {
		name string
		in   goio.Reader
		ends bool
	}{
		{"/dev/null", devnull, false},
		{"閉じた標準入力", closed, false},
		{"標準入力がない", (*os.File)(nil), false},
		{"何も来ないまま閉じたパイプ", pr, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan int, 1)
			go func() {
				var out, errb bytes.Buffer
				done <- Run(ctx, []string{"-data", t.TempDir(), "serve"}, IO{In: c.in, Out: &out, Err: &errb})
			}()
			select {
			case code := <-done:
				if !c.ends || code != 0 {
					t.Fatalf("終わりました: %d", code)
				}
				return
			case <-time.After(500 * time.Millisecond):
				if c.ends {
					t.Fatal("終わりません")
				}
			}
			cancel()
			if code := <-done; code != 0 {
				t.Fatalf("終了コード %d", code)
			}
		})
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
	// 静的チェックはデータフォルダを開かないので、起動している間も使える。
	f := write(t, "s.json", `{"steps": [{"id": "a", "set": {"x": "1"}}]}`)
	if r := andy(t, dir, "", "check", f); r.code != 0 {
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

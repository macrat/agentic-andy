package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/api"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/file"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

// gate は t.block を待たせる。
type env struct {
	t    *testing.T
	url  string
	gate chan struct{}
	svc  *service.Service
}

func setup(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, gate: make(chan struct{})}
	test := op.Family{
		Section:        "test",
		SettingsSchema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}},
		Specs: []*op.Spec{
			{Name: "t.block", Effect: true, Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
				select {
				case <-e.gate:
					return c.Args["value"], nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}},
		},
	}
	svc, err := service.Open(service.Options{
		Dir:      t.TempDir(),
		Secrets:  &secrets.Memory{},
		Families: []op.Family{file.Family, test},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	srv := httptest.NewServer(api.New(svc, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(func() {
		srv.Close()
		svc.Close()
	})
	e.url = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	return e
}

func (e *env) do(method, path, body string, out any) int {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.url+path, strings.NewReader(body))
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			e.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return res.StatusCode
}

type errorsBody struct {
	Errors []struct{ Path, Message string }
}

const scenarioJSON = `{
	"name": "demo",
	"params": {"n": {"type": "integer"}},
	"steps": [
		{"id": "save", "op": "file.write", "args": {"path": "out/n.txt", "content": {"$ref": "n"}}},
		{"id": "back", "op": "file.read", "args": {"path": "out/n.txt", "format": "json"}},
		{"id": "held", "op": "t.block", "args": {"value": {"$add": [{"$ref": "back"}, 1]}}}
	],
	"output": {"$ref": "held"}
}`

func (e *env) approve() {
	e.t.Helper()
	var d struct{ Name, Version string }
	if code := e.do("POST", "/api/drafts", scenarioJSON, &d); code != 200 {
		e.t.Fatalf("draft: %d", code)
	}
	if code := e.do("POST", "/api/drafts/demo/approve", `{"version":"`+d.Version+`"}`, nil); code != 204 {
		e.t.Fatalf("approve: %d", code)
	}
}

func (e *env) waitState(id, want string) map[string]any {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var run map[string]any
		e.do("GET", "/api/runs/"+id, "", &run)
		if run["state"] == want {
			return run
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("state = %v, want %s: %v", run["state"], want, run)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDraftErrorsHavePaths(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var body errorsBody
	code := e.do("POST", "/api/drafts", `{"name":"x","steps":[{"id":"a","op":"file.read","args":{"path":{"$ref":"nope"}}}]}`, &body)
	if code != 400 || len(body.Errors) != 1 || body.Errors[0].Path != "/steps/0/args/path" {
		t.Errorf("%d %+v", code, body)
	}
}

func TestApproveNeedsShownVersion(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.do("POST", "/api/drafts", scenarioJSON, nil)
	var body errorsBody
	if code := e.do("POST", "/api/drafts/demo/approve", `{"version":"old"}`, &body); code != 400 || body.Errors[0].Path != "/version" {
		t.Errorf("%d %+v", code, body)
	}
	if code := e.do("POST", "/api/drafts/none/approve", `{"version":"x"}`, nil); code != 404 {
		t.Errorf("missing draft: %d", code)
	}
}

func TestRunLifecycle(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve()

	var body errorsBody
	if code := e.do("POST", "/api/scenarios/demo/runs", `{"params":{"n":"x"}}`, &body); code != 400 || body.Errors[0].Path != "/params/n" {
		t.Fatalf("bad params: %d %+v", code, body)
	}
	var started struct{ ID string }
	if code := e.do("POST", "/api/scenarios/demo/runs", `{"params":{"n":41}}`, &started); code != 200 {
		t.Fatalf("start: %d", code)
	}

	// 経過を購読しておく
	req, _ := http.NewRequest("GET", e.url+"/api/runs/"+started.ID+"/events", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	close(e.gate)
	run := e.waitState(started.ID, "done")
	if run["output"] != 42.0 {
		t.Errorf("output = %v", run["output"])
	}
	if journal, _ := run["journal"].(map[string]any); len(journal) < 3 {
		t.Errorf("journal = %v", journal)
	}

	types := []string{}
	scanner := bufio.NewScanner(res.Body)
	for scanner.Scan() {
		line, found := strings.CutPrefix(scanner.Text(), "data: ")
		if !found {
			continue
		}
		var ev map[string]any
		json.Unmarshal([]byte(line), &ev)
		types = append(types, ev["type"].(string))
		if ev["type"] == "state" {
			break
		}
	}
	if got := strings.Join(types, ","); got != "start,done,start,done,start,done,state" {
		t.Errorf("events = %s", got)
	}
}

func TestCancelResumeAndResolveEffect(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve()
	var started struct{ ID string }
	e.do("POST", "/api/scenarios/demo/runs", `{"params":{"n":1}}`, &started)
	e.waitStateJournal(started.ID)
	if code := e.do("POST", "/api/runs/"+started.ID+"/cancel", "", nil); code != 204 {
		t.Fatalf("cancel: %d", code)
	}
	run := e.waitState(started.ID, "cancelled")
	_ = run
	if code := e.do("POST", "/api/runs/"+started.ID+"/cancel", "", nil); code != 409 {
		t.Errorf("cancel again: %d", code)
	}

	// 止めた操作は動いたか分からないので、再開すると Interrupted で止まる
	if code := e.do("POST", "/api/runs/"+started.ID+"/resume", "", nil); code != 204 {
		t.Fatalf("resume: %d", code)
	}
	failed := e.waitState(started.ID, "failed")
	runErr := failed["error"].(map[string]any)
	key, _ := runErr["key"].(string)
	if key == "" || runErr["path"] != "/steps/2" {
		t.Fatalf("error = %v", runErr)
	}
	if code := e.do("POST", "/api/runs/"+started.ID+"/effects", `{"key":"`+key+`","done":false}`, nil); code != 204 {
		t.Fatalf("resolve: %d", code)
	}
	close(e.gate)
	e.do("POST", "/api/runs/"+started.ID+"/resume", "", nil)
	if done := e.waitState(started.ID, "done"); done["output"] != 2.0 {
		t.Errorf("output = %v", done["output"])
	}
}

// waitStateJournal は t.block が始まるまで待つ。
func (e *env) waitStateJournal(id string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var run struct{ Journal map[string]any }
		e.do("GET", "/api/runs/"+id, "", &run)
		for k := range run.Journal {
			if strings.HasPrefix(k, "held:") && strings.HasSuffix(k, "!") {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatal("t.block did not start")
}

func TestSettings(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var body errorsBody
	if code := e.do("PUT", "/api/settings", `{"test":{"n":"x"},"other":{}}`, &body); code != 400 || len(body.Errors) != 2 {
		t.Errorf("invalid: %d %+v", code, body)
	}
	if code := e.do("PUT", "/api/settings", `{"test":{"n":1}}`, nil); code != 204 {
		t.Errorf("valid: %d", code)
	}
	var got map[string]any
	e.do("GET", "/api/settings", "", &got)
	if got["test"].(map[string]any)["n"] != 1.0 {
		t.Errorf("settings = %v", got)
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	e := setup(t)
	req, _ := http.NewRequest("GET", e.url+"/api/schema", nil)
	req.Host = "evil.example"
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != 403 {
		t.Errorf("foreign host: %d", res.StatusCode)
	}
	req, _ = http.NewRequest("POST", e.url+"/api/runs/x/cancel", nil)
	if res, _ := http.DefaultClient.Do(req); res.StatusCode != 415 {
		t.Errorf("no content type: %d", res.StatusCode)
	}
	if code := e.do("GET", "/api/nothing", "", nil); code != 404 {
		t.Errorf("unknown: %d", code)
	}
}

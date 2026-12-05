package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/api"
	"github.com/macrat/agentic-andy/internal/coordinator"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/artifact"
	"github.com/macrat/agentic-andy/internal/ops/file"
	"github.com/macrat/agentic-andy/internal/ops/kv"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

type env struct {
	t   *testing.T
	url string
	// gate を閉じるまで t.block は終わらない。
	gate chan struct{}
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
			{Name: "t.send", Effect: true, Args: []*op.Arg{{Name: "value"}}, Run: func(context.Context, *op.Call) (any, error) {
				panic("試しに動かすときは送らない")
			}},
		},
	}
	svc, err := service.Open(service.Options{
		Dir:      t.TempDir(),
		TempDir:  t.TempDir(),
		Secrets:  &secrets.Memory{},
		Families: []op.Family{file.Family, artifact.Family, kv.Family, test},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.New(svc, coordinator.New(svc, &secrets.Memory{}), slog.New(slog.NewTextHandler(io.Discard, nil))))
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
	"params": {"n": {"type": "integer"}},
	"steps": [
		{"id": "save", "op": "file.write", "args": {"path": "out/n.txt", "content": {"$ref": "n"}}},
		{"id": "back", "op": "file.read", "args": {"path": "out/n.txt", "format": "json"}},
		{"id": "held", "op": "t.block", "args": {"value": {"$add": [{"$ref": "back"}, 1]}}}
	],
	"output": {"$ref": "held"}
}`

const taskJSON = `{"scenario": ` + scenarioJSON + `}`

// approve は task を demo の下書きに置いて承認する。
func (e *env) approve(task string) {
	e.t.Helper()
	var d struct{ Version string }
	if code := e.do("PUT", "/api/tasks/demo/draft", task, &d); code != 200 {
		e.t.Fatalf("draft: %d", code)
	}
	if code := e.do("POST", "/api/tasks/demo/approve", `{"version":"`+d.Version+`"}`, nil); code != 204 {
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
	code := e.do("PUT", "/api/tasks/x/draft", `{"scenario":{"steps":[{"id":"a","op":"file.read","args":{"path":{"$ref":"nope"}}}]}}`, &body)
	if code != 400 || len(body.Errors) != 1 || body.Errors[0].Path != "/scenario/steps/0/args/path" {
		t.Errorf("%d %+v", code, body)
	}
	if code := e.do("PUT", "/api/tasks/Bad_Name/draft", taskJSON, nil); code != 400 {
		t.Errorf("bad name: %d", code)
	}
}

func TestApproveNeedsShownVersion(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.do("PUT", "/api/tasks/demo/draft", taskJSON, nil)
	var body errorsBody
	if code := e.do("POST", "/api/tasks/demo/approve", `{"version":"old"}`, &body); code != 400 || body.Errors[0].Path != "/version" {
		t.Errorf("%d %+v", code, body)
	}
	if code := e.do("POST", "/api/tasks/none/approve", `{"version":"x"}`, nil); code != 404 {
		t.Errorf("missing draft: %d", code)
	}
	// 承認するまでは動かせない
	if code := e.do("POST", "/api/tasks/demo/runs", "", nil); code != 404 {
		t.Errorf("start unapproved: %d", code)
	}
}

func TestRunLifecycle(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve(taskJSON)

	var body errorsBody
	if code := e.do("POST", "/api/tasks/demo/runs", `{"params":{"n":"x"}}`, &body); code != 400 || body.Errors[0].Path != "/params/n" {
		t.Fatalf("bad params: %d %+v", code, body)
	}
	var started struct{ ID string }
	if code := e.do("POST", "/api/tasks/demo/runs", `{"params":{"n":41}}`, &started); code != 200 {
		t.Fatalf("start: %d", code)
	}

	// 経過を購読しておく
	stream := e.stream("/api/runs/" + started.ID + "/events")

	close(e.gate)
	run := e.waitState(started.ID, "done")
	if run["output"] != 42.0 {
		t.Errorf("output = %v", run["output"])
	}
	if journal, _ := run["journal"].(map[string]any); len(journal) < 3 {
		t.Errorf("journal = %v", journal)
	}

	types := []string{}
	for ev := range events(stream) {
		types = append(types, ev["type"].(string))
		if ev["state"] == "done" {
			break
		}
	}
	if got := strings.Join(types, ","); got != "state,start,done,start,done,start,done,state" {
		t.Errorf("events = %s", got)
	}

	var runs []map[string]any
	if e.do("GET", "/api/runs?task=demo", "", &runs); len(runs) != 1 {
		t.Errorf("runs of demo = %v", runs)
	}
	if e.do("GET", "/api/runs?task=other", "", &runs); len(runs) != 0 {
		t.Errorf("runs of other = %v", runs)
	}
}

// events は Server-Sent Events の data を順に返す。
func events(r io.Reader) func(yield func(map[string]any) bool) {
	return func(yield func(map[string]any) bool) {
		scanner := bufio.NewScanner(r)
		for scanner.Scan() {
			line, found := strings.CutPrefix(scanner.Text(), "data: ")
			if !found {
				continue
			}
			var ev map[string]any
			if err := json.Unmarshal([]byte(line), &ev); err != nil || !yield(ev) {
				return
			}
		}
	}
}

func TestAllEventsStreamsNewEventsOfEveryRun(t *testing.T) {
	t.Parallel()
	e := setup(t)
	close(e.gate)
	e.approve(taskJSON)
	var first struct{ ID string }
	e.do("POST", "/api/tasks/demo/runs", `{"params":{"n":1}}`, &first)
	e.waitState(first.ID, "done")

	// 購読する前の経過は送らない
	stream := e.stream("/api/events")
	var second struct{ ID string }
	e.do("POST", "/api/tasks/demo/runs", `{"params":{"n":2}}`, &second)
	for ev := range events(stream) {
		if ev["run"] != second.ID || ev["task"] != "demo" {
			t.Fatalf("event = %v", ev)
		}
		if body := ev["event"].(map[string]any); body["state"] == "done" {
			return
		}
	}
	t.Error("stream ended")
}

func TestTaskManagement(t *testing.T) {
	t.Parallel()
	e := setup(t)
	type task struct {
		Name     string
		Approved bool
		Enabled  bool
		Pending  bool
		Next     *time.Time
		Trigger  map[string]any
		Current  *struct{ Version string }
		Draft    *struct{ Version string }
	}
	// 承認を待つ新しいタスクは、承認済みの版がない
	var list []task
	e.do("PUT", "/api/tasks/demo/draft", taskJSON, nil)
	e.do("GET", "/api/tasks", "", &list)
	if len(list) != 1 || list[0].Approved || !list[0].Pending {
		t.Fatalf("new = %+v", list)
	}

	e.approve(`{"trigger": {"schedule": "0 8 * * *", "args": {"n": 1}}, "scenario": ` + scenarioJSON + `}`)
	e.do("GET", "/api/tasks", "", &list)
	if len(list) != 1 || !list[0].Approved || !list[0].Enabled || list[0].Pending || list[0].Next == nil || list[0].Trigger["schedule"] != "0 8 * * *" {
		t.Fatalf("tasks = %+v", list)
	}

	// 無効にすると次の起動はない
	if code := e.do("PUT", "/api/tasks/demo/enabled", `{"enabled":false}`, nil); code != 204 {
		t.Fatalf("disable: %d", code)
	}
	get := func() (got task) {
		e.do("GET", "/api/tasks/demo", "", &got)
		return got
	}
	got := get()
	if got.Enabled || got.Next != nil || got.Current == nil || got.Draft != nil {
		t.Errorf("disabled = %+v", got)
	}

	// 変更の下書きは承認を待ち、承認しても無効のまま
	e.do("PUT", "/api/tasks/demo/draft", taskJSON, nil)
	got = get()
	if !got.Pending || got.Draft == nil || got.Draft.Version == got.Current.Version {
		t.Errorf("pending = %+v", got)
	}
	e.approve(taskJSON)
	got = get()
	if got.Enabled || got.Pending || got.Trigger != nil {
		t.Errorf("approved = %+v", got)
	}

	if code := e.do("DELETE", "/api/tasks/demo", "", nil); code != 204 {
		t.Fatalf("delete: %d", code)
	}
	if code := e.do("GET", "/api/tasks/demo", "", nil); code != 404 {
		t.Errorf("deleted: %d", code)
	}
	if code := e.do("PUT", "/api/tasks/demo/enabled", `{"enabled":true}`, nil); code != 404 {
		t.Errorf("enable deleted: %d", code)
	}
}

func TestCancelResumeAndResolveEffect(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve(taskJSON)
	var started struct{ ID string }
	e.do("POST", "/api/tasks/demo/runs", `{"params":{"n":1}}`, &started)
	e.waitStateJournal(started.ID)
	if code := e.do("POST", "/api/runs/"+started.ID+"/cancel", "", nil); code != 204 {
		t.Fatalf("cancel: %d", code)
	}
	e.waitState(started.ID, "cancelled")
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

func TestSecretsListNamesOnly(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.do("PUT", "/api/secrets", `{"origin":"https://B.example.com/login","name":"password","value":"x"}`, nil)
	e.do("PUT", "/api/secrets", `{"origin":"https://a.example.com","name":"user","value":"y"}`, nil)
	e.do("PUT", "/api/secrets", `{"origin":"https://a.example.com","name":"user","value":"z"}`, nil)
	var got []map[string]any
	e.do("GET", "/api/secrets", "", &got)
	want := []map[string]any{
		{"origin": "https://a.example.com", "name": "user"},
		{"origin": "https://b.example.com", "name": "password"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("secrets = %v", got)
	}
	if code := e.do("DELETE", "/api/secrets", `{"origin":"https://a.example.com","name":"user"}`, nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
	e.do("GET", "/api/secrets", "", &got)
	if !reflect.DeepEqual(got, want[1:]) {
		t.Errorf("after delete = %v", got)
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

func TestArtifacts(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve(`{"scenario": {"steps": [
		{"id": "pdf", "op": "file.write", "args": {"path": "out/a.pdf", "content": "%PDF-1.4"}},
		{"id": "html", "op": "file.write", "args": {"path": "page.html", "content": "<script>alert(1)</script>"}},
		{"id": "a", "op": "artifact.save", "args": {"path": "out/a.pdf", "name": "請求書.pdf"}},
		{"id": "b", "op": "artifact.save", "args": {"path": "page.html"}}
	]}}`)
	var started struct{ ID string }
	e.do("POST", "/api/tasks/demo/runs", "", &started)
	run := e.waitState(started.ID, "done")
	if got := run["artifacts"].([]any); len(got) != 2 {
		t.Fatalf("artifacts = %v", got)
	}

	var list []map[string]any
	if code := e.do("GET", "/api/artifacts?task=demo", "", &list); code != 200 || len(list) != 2 {
		t.Fatalf("list: %d %v", code, list)
	}
	for _, a := range list {
		created, _ := time.Parse(time.RFC3339Nano, a["createdAt"].(string))
		expires, _ := time.Parse(time.RFC3339Nano, a["expiresAt"].(string))
		if a["run"] != started.ID || expires.Sub(created) < 364*24*time.Hour {
			t.Errorf("artifact = %v", a)
		}
	}

	get := func(path string) *http.Response {
		t.Helper()
		res, err := http.Get(e.url + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res
	}
	pdf := "/api/runs/" + started.ID + "/artifacts/" + url.PathEscape("請求書.pdf")
	if res := get(pdf); res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(res.Header.Get("Content-Disposition"), "inline") {
		t.Errorf("pdf: %d %v", res.StatusCode, res.Header)
	}
	if res := get(pdf + "?download=1"); !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("download: %v", res.Header)
	}
	// 外から来うる HTML は、API と同じオリジンで開かせない
	if res := get("/api/runs/" + started.ID + "/artifacts/page.html"); !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Errorf("html: %v", res.Header)
	}

	if code := e.do("DELETE", "/api/runs/"+started.ID+"/artifacts/page.html", "", nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if res := get("/api/runs/" + started.ID + "/artifacts/page.html"); res.StatusCode != 404 {
		t.Errorf("deleted: %d", res.StatusCode)
	}
	// 外から渡すファイルは、タスクのアーティファクトとして置く
	var put map[string]any
	if code := e.do("PUT", "/api/tasks/demo/artifacts/in.csv", `{"content":"YSxi"}`, &put); code != 200 || put["task"] != "demo" || put["size"] != 3.0 {
		t.Errorf("put: %d %v", code, put)
	}
	if code := e.do("PUT", "/api/tasks/demo/artifacts/a%5Cb", `{"content":"YSxi"}`, nil); code != 400 {
		t.Errorf("put a\\b: %d", code)
	}
	// 実行を消してもアーティファクトは残る
	if code := e.do("DELETE", "/api/runs/"+started.ID, "", nil); code != 204 {
		t.Errorf("delete run: %d", code)
	}
	if code := e.do("GET", "/api/runs/"+started.ID, "", nil); code != 404 {
		t.Errorf("deleted run: %d", code)
	}
	if res := get(pdf); res.StatusCode != 200 {
		t.Errorf("artifact after the run is deleted: %d", res.StatusCode)
	}
}

// 共有する値は、実行やタスクをまたいで引き継げる。
func TestValues(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.approve(`{"scenario": {"steps": [
		{"id": "prev", "op": "kv.get", "args": {"store": "counter", "key": "n"}},
		{"id": "next", "op": "kv.set", "args": {"store": "counter", "key": "n", "value": {"$add": [{"$if": [{"$eq": [{"$ref": "prev"}, null]}, 0, {"$ref": "prev"}]}, 1]}}}
	], "output": {"$ref": "prev"}}}`)
	for _, want := range []any{nil, 1.0} {
		var started struct{ ID string }
		e.do("POST", "/api/tasks/demo/runs", "", &started)
		if run := e.waitState(started.ID, "done"); run["output"] != want {
			t.Errorf("output = %v, want %v", run["output"], want)
		}
	}
	if code := e.do("PUT", "/api/kv/counter/m", `{"value":{"a":1}}`, nil); code != 204 {
		t.Errorf("put: %d", code)
	}
	var list []map[string]any
	if e.do("GET", "/api/kv?store=counter", "", &list); len(list) != 2 || list[1]["key"] != "n" || list[1]["value"] != 2.0 {
		t.Errorf("list = %v", list)
	}
	if code := e.do("DELETE", "/api/kv/counter/n", "", nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if e.do("GET", "/api/kv", "", &list); len(list) != 1 {
		t.Errorf("after delete = %v", list)
	}
}

func TestChat(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var messages []any
	if code := e.do("GET", "/api/chat", "", &messages); code != 200 || len(messages) != 0 {
		t.Errorf("GET /api/chat = %d %v", code, messages)
	}
	var errs errorsBody
	if code := e.do("POST", "/api/chat", `{"text":""}`, &errs); code != 400 || errs.Errors[0].Path != "/text" {
		t.Errorf("POST /api/chat = %d %+v", code, errs)
	}
}

func TestTrialRunsDraftWithoutSending(t *testing.T) {
	t.Parallel()
	e := setup(t)
	task := `{"trigger": {"schedule": "0 9 * * *", "args": {"n": 1}}, "scenario": {
		"params": {"n": {"type": "integer"}},
		"steps": [{"id": "send", "op": "t.send", "args": {"value": {"$ref": "n"}}}],
		"output": {"$ref": "n"}
	}}`
	if code := e.do("PUT", "/api/tasks/demo/draft", task, nil); code != 200 {
		t.Fatalf("draft: %d", code)
	}
	if code := e.do("POST", "/api/tasks/demo/runs", `{}`, nil); code != 404 {
		t.Errorf("start unapproved: %d", code)
	}
	var started struct{ ID string }
	if code := e.do("POST", "/api/tasks/demo/runs", `{"trial":true}`, &started); code != 200 {
		t.Fatalf("trial: %d", code)
	}
	run := e.waitState(started.ID, "done")
	if run["trial"] != true || run["output"] != 1.0 {
		t.Errorf("run = %v", run)
	}
	var evs []map[string]any
	for ev := range events(e.stream("/api/runs/" + started.ID + "/events")) {
		evs = append(evs, ev)
		if ev["state"] == "done" {
			break
		}
	}
	if len(evs) < 2 || evs[1]["type"] != "skip" || evs[1]["path"] != "/steps/0" {
		t.Errorf("events = %v", evs)
	}
	var tasks []map[string]any
	if e.do("GET", "/api/tasks", "", &tasks); len(tasks) != 1 || tasks[0]["last"] != nil {
		t.Errorf("trial runs are not the last run of the task: %v", tasks)
	}
}

func TestSchedulerPause(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var got struct{ Paused bool }
	if e.do("GET", "/api/scheduler", "", &got); got.Paused {
		t.Fatal("paused at first")
	}
	if code := e.do("PUT", "/api/scheduler", `{}`, nil); code != 400 {
		t.Errorf("empty body: %d", code)
	}
	stream := bufio.NewScanner(e.stream("/api/events"))
	if code := e.do("PUT", "/api/scheduler", `{"paused":true}`, nil); code != 204 {
		t.Fatalf("pause: %d", code)
	}
	if e.do("GET", "/api/scheduler", "", &got); !got.Paused {
		t.Error("not paused")
	}
	// 画面にも知らせる
	for want := range strings.SplitSeq("event: scheduler\ndata: {\"paused\":true}", "\n") {
		if !stream.Scan() || stream.Text() != want {
			t.Fatalf("stream = %q, want %q", stream.Text(), want)
		}
	}
}

// stream は path の Server-Sent Events の本文を返す。テストの終わりに閉じる。
func (e *env) stream(path string) io.Reader {
	e.t.Helper()
	res, err := http.Get(e.url + path)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { res.Body.Close() })
	return res.Body
}

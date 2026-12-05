package scenario_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/schema"
)

var llmSchema = schema.MustCompile(scenario.Schema(ops.Catalog))

func decode(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestExamples(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob("../../examples/*.json")
	if len(files) == 0 {
		t.Fatal("no examples")
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scenario.LoadTask(raw, ops.Catalog); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if errs := llmSchema.Validate(decode(t, string(raw)), ""); errs != nil {
			t.Errorf("%s: JSON Schema: %v", f, errs)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, json, path, message string
		// schema は、LLM に渡す JSON Schema でも誤りになるか。
		schema bool
	}{
		{"unknown key", `{"steps":[],"x":1}`, "/x", "知らないキー", true},
		{"no kind", `{"steps":[{"id":"s"}]}`, "/steps/0", "どれか 1 つのキー", true},
		{"two kinds", `{"steps":[{"id":"s","fail":"x","wait":"P1D"}]}`, "/steps/0", "1 つだけ", true},
		{"unknown op", `{"steps":[{"id":"s","op":"nope"}]}`, "/steps/0/op", "op は", true},
		{"missing arg", `{"steps":[{"id":"s","op":"file.read","args":{}}]}`, "/steps/0/args", "path がありません", true},
		{"unknown arg", `{"steps":[{"id":"s","op":"file.exists","args":{"path":"a","x":1}}]}`, "/steps/0/args/x", "知らないキー", true},
		{"literal arg", `{"steps":[{"id":"s","op":"file.read","args":{"path":"a","format":"xml"}}]}`, "/steps/0/args/format", "", true},
		{"literal check", `{"steps":[{"id":"s","op":"llm","args":{"prompt":"p","schema":{"type":1}}}]}`, "/steps/0/args/schema", "JSON Schema として読めません", false},
		{"literal is not expr", `{"steps":[{"id":"s","op":"file.read","args":{"path":"a","format":{"$ref":"x"}}}]}`, "/steps/0/args/format", "", true},
		{"secret outside fill", `{"steps":[{"id":"s","op":"file.write","args":{"path":"a","content":{"$secret":"pw"}}}]}`, "/steps/0/args/content/$secret", "$secret", true},
		{"fill is list", `{"origins":["https://a.example"],"steps":[{"id":"s","op":"browser.click","args":{"selector":"b","fill":{"#a":"x"}}}]}`, "/steps/0/args/fill", "配列ではありません", true},
		{"fill needs selector", `{"origins":["https://a.example"],"steps":[{"id":"s","op":"browser.click","args":{"selector":"b","fill":[{"value":"x"}]}}]}`, "/steps/0/args/fill/0", "selector がありません", true},
		{"fill unknown key", `{"origins":["https://a.example"],"steps":[{"id":"s","op":"browser.click","args":{"selector":"b","fill":[{"selector":"#a","value":"x","x":1}]}}]}`, "/steps/0/args/fill/0/x", "知らないキー", true},
		{"bad expr", `{"steps":[{"id":"s","fail":{"$eq":[1]}}]}`, "/steps/0/fail/$eq", "2 個", true},
		{"wait", `{"steps":[{"id":"s","wait":"3 days"}]}`, "/steps/0/wait", "ISO 8601", false},
		{"concurrency", `{"steps":[{"id":"s","foreach":[],"as":"x","concurrency":0,"steps":[]}]}`, "/steps/0/concurrency", "1 以上", true},
		{"then is block", `{"steps":[{"id":"s","if":true,"then":[]}]}`, "/steps/0/then", "オブジェクト", true},
		{"duplicate", `{"steps":[{"id":"s","fail":"x"},{"id":"s","fail":"y"}]}`, "/steps/1/id", "重複", false},
		{"undefined", `{"steps":[{"id":"s","fail":{"$ref":"x"}}]}`, "/steps/0/fail", "未定義の名前です: x", false},
		{"inner name", `{"steps":[{"id":"t","try":[{"id":"in","op":"file.exists","args":{"path":"a"}}]},{"id":"s","fail":{"$ref":"in"}}],"output":null}`, "/steps/1/fail", "見えない", false},
		{"other branch", `{"steps":[{"id":"s","if":true,"then":{"steps":[{"id":"x","op":"file.exists","args":{"path":"a"}}]},"else":{"steps":[],"output":{"$ref":"x"}}}]}`, "/steps/0", "見えない", false},
		{"later name", `{"steps":[{"id":"s","fail":{"$ref":"t"}},{"id":"t","op":"file.exists","args":{"path":"a"}}]}`, "/steps/0/fail", "見えない", false},
		{"wait has no output", `{"steps":[{"id":"w","wait":"PT1S"}],"output":{"$ref":"w"}}`, "/output", "見えない", false},
		{"function args", `{"functions":{"f":{"params":{"x":{}},"steps":[]}},"steps":[{"id":"s","call":"f"}]}`, "/steps/0/args", "引数は x", false},
		{"undefined function", `{"steps":[{"id":"s","call":"f"}]}`, "/steps/0/call", "未定義の関数", false},
		{"recursion", `{"functions":{"f":{"steps":[{"id":"s","call":"g"}]},"g":{"steps":[{"id":"s","call":"f"}]}},"steps":[]}`, "/functions/f", "自分を呼べない", false},
		{"function scope", `{"params":{"p":{}},"functions":{"f":{"steps":[{"id":"s","fail":{"$ref":"p"}}]}},"steps":[]}`, "/functions/f/steps/0/fail", "未定義の名前です: p", false},
		{"params plain", `{"params":{"p":{"$ref":"#/x"}},"steps":[]}`, "/params/p/$ref", "$ref", true},
		{"origins", `{"steps":[{"id":"s","op":"browser.open","args":{"url":"https://a.example"}}]}`, "/steps/0/op", "origins が要る", false},
		{"outside origin", `{"origins":["https://a.example"],"steps":[{"id":"s","op":"browser.open","args":{"url":"https://b.example/x"}}]}`, "/steps/0/args/url", "origins の外", false},
		{"bad origin", `{"origins":["file:///x"],"steps":[]}`, "/origins/0", "http か https", false},
		{"login function missing", `{"login":{"when":"#pw","call":"f"},"steps":[]}`, "/login/call", "未定義の関数です: f", false},
		{"login function params", `{"login":{"when":"#pw","call":"f"},"functions":{"f":{"params":{"x":{}},"steps":[]}},"steps":[]}`, "/login/call", "引数を取れない", false},
		{"login function called", `{"login":{"when":"#pw","call":"f"},"functions":{"f":{"steps":[]}},"steps":[{"id":"s","call":"f"}]}`, "/steps/0/call", "自動で呼ぶ", false},
		{"login when empty", `{"login":{"when":"","call":"f"},"functions":{"f":{"steps":[]}},"steps":[]}`, "/login/when", "空", true},
		{"browser in parallel", `{"origins":["https://a.example"],"functions":{"f":{"steps":[{"id":"s","op":"browser.read","args":{"selector":"a"}}]}},"steps":[{"id":"s","foreach":[1],"as":"x","concurrency":2,"steps":[{"id":"c","call":"f"}]}]}`, "/steps/0/concurrency", "ブラウザを使えない", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			task := `{"scenario":` + tt.json + `}`
			_, err := scenario.LoadTask([]byte(task), ops.Catalog)
			if err == nil {
				t.Fatal("no error")
			}
			found := false
			for _, e := range diag.From(err) {
				found = found || (e.Path == "/scenario"+tt.path && strings.Contains(e.Message, tt.message))
			}
			if !found {
				t.Errorf("errors = %v, want %s %q", err, tt.path, tt.message)
			}
			if got := llmSchema.Validate(decode(t, task), "") != nil; got != tt.schema {
				t.Errorf("JSON Schema rejects = %v, want %v", got, tt.schema)
			}
		})
	}
}

func TestTrigger(t *testing.T) {
	t.Parallel()
	tests := []struct{ json, path, message string }{
		{`{"trigger":{"schedule":"every day"},"scenario":{"steps":[]}}`, "/trigger/schedule", "cron"},
		{`{"trigger":{"schedule":"0 9 * * *"},"scenario":{"params":{"p":{"type":"string"}},"steps":[]}}`, "/trigger/args", "引数は p"},
		{`{"trigger":{"schedule":"0 9 * * *","args":{"p":1}},"scenario":{"params":{"p":{"type":"string"}},"steps":[]}}`, "/trigger/args/p", ""},
		{`{"trigger":{"schedule":"0 9 * * *"}}`, "", "scenario がありません"},
		{`{"trigger":{},"scenario":{"steps":[]}}`, "/trigger", "どれか 1 つ"},
		{`{"trigger":{"schedule":"0 9 * * *","watch":{"folder":"/in","pattern":"*","param":"f"}},"scenario":{"params":{"f":{"type":"string"}},"steps":[]}}`, "/trigger", "1 つだけ"},
		{`{"trigger":{"watch":{"folder":"in","pattern":"*","param":"f"}},"scenario":{"params":{"f":{"type":"string"}},"steps":[]}}`, "/trigger/watch/folder", "絶対パス"},
		{`{"trigger":{"watch":{"folder":"/in","pattern":"[","param":"f"}},"scenario":{"params":{"f":{"type":"string"}},"steps":[]}}`, "/trigger/watch/pattern", "glob"},
		{`{"trigger":{"watch":{"folder":"/in","pattern":"*","param":"f"}},"scenario":{"steps":[]}}`, "/trigger/watch/param", "params にありません"},
		{`{"trigger":{"watch":{"folder":"/in","pattern":"*","param":"f"}},"scenario":{"params":{"f":{"type":"integer"}},"steps":[]}}`, "/trigger/watch/param", "文字列"},
		{`{"trigger":{"watch":{"folder":"/in","pattern":"*","param":"f"},"args":{"f":"x"}},"scenario":{"params":{"f":{"type":"string"}},"steps":[]}}`, "/trigger/args/f", "書けません"},
		{`{"trigger":{"watch":{"folder":"/in","pattern":"*","param":"f"}},"scenario":{"params":{"f":{"type":"string"},"g":{}},"steps":[]}}`, "/trigger/args", "引数は"},
	}
	for _, tt := range tests {
		_, err := scenario.LoadTask([]byte(tt.json), ops.Catalog)
		errs := diag.From(err)
		if err == nil || errs[0].Path != tt.path || !strings.Contains(errs[0].Message, tt.message) {
			t.Errorf("%s: %v", tt.json, err)
		}
		if tt.path == "/trigger" && llmSchema.Validate(decode(t, tt.json), "") == nil {
			t.Errorf("%s: JSON Schema accepts", tt.json)
		}
	}
	task, err := scenario.LoadTask([]byte(`{"trigger":{"schedule":"CRON_TZ=UTC 0 9 * * *","args":{"p":"x"}},"scenario":{"params":{"p":{"type":"string"}},"steps":[]}}`), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if got := task.Trigger.Next(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("Next = %v", got)
	}

	raw := `{"trigger":{"watch":{"folder":"/in","pattern":"**/*.pdf","param":"f"},"args":{"to":"a@example.com"}},"scenario":{
		"params":{"f":{"type":"string"},"to":{"type":"string"}},
		"steps":[
			{"id":"text","op":"pdf.text","args":{"path":{"$ref":"f"}}},
			{"id":"post","op":"mcp","args":{"server":"mail","tool":"send","args":{"to":{"$ref":"to"},"text":{"$ref":"text"}}}}
		]}}`
	if err := llmSchema.Validate(decode(t, raw), ""); err != nil {
		t.Errorf("JSON Schema rejects watch: %v", err)
	}
	task, err = scenario.LoadTask([]byte(raw), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if !task.Trigger.Next(time.Now()).IsZero() {
		t.Error("watch has Next")
	}
	want := []scenario.Flow{
		{Step: "text", Path: "/steps/0", To: "pdf.text", From: []string{"watch:/in"}, Trial: true},
		{Step: "post", Path: "/steps/1", To: "mcp:mail/send", From: []string{"param:to", "pdf.text:text", "watch:/in"}},
	}
	if got := task.Flows(); !reflect.DeepEqual(got, want) {
		t.Errorf("Flows =\n%+v\nwant\n%+v", got, want)
	}
}

func TestCheckParams(t *testing.T) {
	t.Parallel()
	s, err := scenario.Load([]byte(`{"params":{"n":{"type":"integer"}},"steps":[]}`), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if errs := scenario.CheckParams(s, map[string]any{"n": 1.0}, ""); errs != nil {
		t.Errorf("valid: %v", errs)
	}
	if errs := scenario.CheckParams(s, map[string]any{"n": "x"}, "/params"); len(errs) != 1 || errs[0].Path != "/params/n" {
		t.Errorf("type: %v", errs)
	}
	if errs := scenario.CheckParams(s, map[string]any{}, ""); len(errs) != 1 || !strings.Contains(errs[0].Message, "引数は n") {
		t.Errorf("names: %v", errs)
	}
}

func TestFlows(t *testing.T) {
	t.Parallel()
	s, err := scenario.Load([]byte(`{
		
		"params": {"to": {}},
		"origins": ["https://a.example"],
		"functions": {"send": {"params": {"body": {}}, "steps": [
			{"id": "post", "op": "mcp", "args": {"server": "chat", "tool": "post", "args": {"text": {"$ref": "body"}}}}
		]}},
		"steps": [
			{"id": "page", "op": "browser.open", "args": {"url": "https://a.example/"}},
			{"id": "login", "op": "browser.click", "args": {"selector": "b", "navigate": true, "fill": [{"selector": "#pw", "value": {"$secret": "pw"}}]}},
			{"id": "title", "op": "browser.read", "args": {"selector": "h1"}},
			{"id": "ok", "if": {"$ne": [{"$ref": "title"}, ""]}, "then": {"steps": [
				{"id": "c", "call": "send", "args": {"body": {"$ref": "to"}}}
			]}}
		]
	}`), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	got := scenario.Flows(s, nil)
	want := []scenario.Flow{
		{Step: "page", Path: "/steps/0", To: "browser.open:https://a.example/", From: []string{}, Trial: true},
		{Step: "login", Path: "/steps/1", To: "browser.click", From: []string{"secret:pw"}, Trial: true},
		{Step: "title", Path: "/steps/2", To: "browser.read", From: []string{}, Trial: true},
		{Step: "c.post", Path: "/functions/send/steps/0", To: "mcp:chat/post", From: []string{"browser.read:title", "param:to"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Flows =\n%+v\nwant\n%+v", got, want)
	}
}

// ログインし直す関数の操作も承認画面に出し、読むためのものなら試しでも動かす。
func TestFlowsShowLogin(t *testing.T) {
	t.Parallel()
	s, err := scenario.Load([]byte(`{
		"origins": ["https://a.example"],
		"login": {"when": "#pw", "call": "login"},
		"functions": {"login": {"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "https://a.example/login"}},
			{"id": "submit", "op": "browser.click", "args": {"selector": "b", "navigate": true, "fill": [{"selector": "#pw", "value": {"$secret": "pw"}}]}}
		]}},
		"steps": [{"id": "page", "op": "browser.open", "args": {"url": "https://a.example/"}}]
	}`), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	want := []scenario.Flow{
		{Step: "page", Path: "/steps/0", To: "browser.open:https://a.example/", From: []string{}, Trial: true},
		{Step: "login.open", Path: "/functions/login/steps/0", To: "browser.open:https://a.example/login", From: []string{}, Trial: true},
		{Step: "login.submit", Path: "/functions/login/steps/1", To: "browser.click", From: []string{"secret:pw"}, Trial: true},
	}
	if got := scenario.Flows(s, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("Flows =\n%+v\nwant\n%+v", got, want)
	}
}

func TestDuration(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 31, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		text string
		want time.Time
	}{
		{"P3D", start.AddDate(0, 0, 3)},
		{"P1M", time.Date(2026, 3, 3, 12, 0, 0, 0, time.UTC)},
		{"P1W", start.AddDate(0, 0, 7)},
		{"PT1H30M", start.Add(90 * time.Minute)},
		{"PT0.5S", start.Add(500 * time.Millisecond)},
		{"P1DT1S", start.AddDate(0, 0, 1).Add(time.Second)},
	}
	for _, tt := range tests {
		d, err := scenario.ParseDuration(tt.text)
		if err != nil {
			t.Fatal(err)
		}
		if got := d.After(start); !got.Equal(tt.want) {
			t.Errorf("%s: %v, want %v", tt.text, got, tt.want)
		}
	}
	for _, bad := range []string{"P", "PT", "P1DT", "1D", "P-1D", ""} {
		if _, err := scenario.ParseDuration(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// LLM に直接見せるファイルは、作業フォルダのファイルとして出どころに出す。式で決めるパスは * にする。
func TestFlowsShowFilesRead(t *testing.T) {
	t.Parallel()
	s, err := scenario.Load([]byte(`{
		"params": {"path": {"type": "string"}},
		"steps": [
			{"id": "read", "op": "llm", "args": {"prompt": "読んで", "files": ["in/scan.pdf", {"$ref": "path"}]}}
		]
	}`), ops.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	got := scenario.Flows(s, nil)
	want := []scenario.Flow{{Step: "read", Path: "/steps/0", To: "llm", From: []string{"file:*", "file:in/scan.pdf", "param:path"}, Trial: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Flows =\n%+v\nwant\n%+v", got, want)
	}
}

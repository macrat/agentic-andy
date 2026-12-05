package investigate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/secrets"
)

func input() Input {
	return Input{
		Task:     "apply",
		Run:      "r1",
		Scenario: json.RawMessage(`{"steps":[{"id":"go","op":"browser.click","args":{"selector":"#old"}}]}`),
		Params:   json.RawMessage(`{}`),
		Error:    json.RawMessage(`{"path":"/steps/0","message":"#old がありません"}`),
		Journal: map[string]json.RawMessage{
			"a": json.RawMessage(`"` + strings.Repeat("x", journalValue+10) + `"`),
		},
		Files: fstest.MapFS{
			"out/a.txt": {Data: []byte("あいう")},
			"doc.pdf":   {Data: []byte("%PDF\x00\x01")},
		},
		Events:  []json.RawMessage{json.RawMessage(`{"type":"error","path":"/steps/0"}`)},
		Pages:   map[string]string{"browser": "URL: https://example.com/\n" + strings.Repeat("p", chunk+5)},
		Current: json.RawMessage(`{"scenario":{"steps":[{"id":"go","op":"browser.click","args":{"selector":"#old"}}]}}`),
		Schema:  map[string]any{"type": "object"},
		Check: func(task []byte) error {
			if !strings.Contains(string(task), "#new") {
				return errors.New("/scenario/steps/0/args/selector: 違います")
			}
			return nil
		},
	}
}

// run は、calls のツールを順に呼んでから文章で答える模擬の LLM で調べる。calls は [ツール名, 引数] の列。
// results はツールの結果(LLM に返した文)。
func run(t *testing.T, in Input, calls [][2]string) (Report, []string, error) {
	t.Helper()
	var mu sync.Mutex
	var results []string
	step := 0
	srv := httptest.NewServer(fakeai.AI{Converse: func(messages []fakeai.Message) fakeai.Reply {
		mu.Lock()
		defer mu.Unlock()
		if step == 0 && !strings.Contains(messages[len(messages)-1].Text, "#old がありません") {
			t.Errorf("material has no error: %+v", messages)
		}
		for _, r := range messages[len(messages)-1].Results {
			// 成功なら JSON。文字列ならほどく。失敗ならエラーの文そのもの。
			out := r.Output
			var text string
			if json.Unmarshal([]byte(out), &text) == nil {
				out = text
			}
			results = append(results, out)
		}
		if step == len(calls) {
			return fakeai.Reply{Text: "おわり"}
		}
		c := calls[step]
		step++
		return fakeai.Reply{Calls: []fakeai.Call{{ID: fmt.Sprint(step), Name: c[0], Input: json.RawMessage(c[1])}}}
	}}.Handler())
	t.Cleanup(srv.Close)
	llmSettings, _ := json.Marshal(map[string]any{
		"model":     "fake/m",
		"providers": map[string]any{"fake": map[string]any{"type": "openai", "baseURL": srv.URL + "/v1"}},
	})
	in.Settings = map[string]json.RawMessage{"llm": llmSettings}
	r, err := Investigator{Secrets: &secrets.Memory{}}.Run(context.Background(), in)
	mu.Lock()
	defer mu.Unlock()
	return r, results, err
}

func TestReportIsCheckedUntilValid(t *testing.T) {
	t.Parallel()
	r, results, err := run(t, input(), [][2]string{
		{"read_schema", `{}`},
		{"report", `{"cause":"c","fix":"f","action":"edit"}`},
		{"report", `{"cause":"c","fix":"f","action":"edit","proposal":{"scenario":"#old"}}`},
		{"report", `{"cause":" セレクタが変わった ","fix":"#new にした","action":"edit","proposal":{"scenario":"#new"}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Cause != "セレクタが変わった" || r.Action != Edit || string(r.Proposal) != `{"scenario":"#new"}` {
		t.Errorf("report = %+v", r)
	}
	if results[0] != `{"type":"object"}` || !strings.Contains(results[1], "proposal") ||
		!strings.Contains(results[2], "/scenario/steps/0/args/selector") || !strings.Contains(results[3], "受け取りました") {
		t.Errorf("results = %q", results)
	}
}

func TestRetryDropsProposalAndDeletedTaskCannotBeEdited(t *testing.T) {
	t.Parallel()
	in := input()
	in.Current = nil
	r, results, err := run(t, in, [][2]string{
		{"report", `{"cause":"c","fix":"f","action":"edit","proposal":{"scenario":"#new"}}`},
		{"report", `{"cause":"c","fix":"f","action":"retry","proposal":{"scenario":"#new"}}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != Retry || r.Proposal != nil || !strings.Contains(results[0], "消されている") {
		t.Errorf("report = %+v, results = %q", r, results)
	}
}

func TestNoReportFails(t *testing.T) {
	t.Parallel()
	if _, _, err := run(t, input(), nil); err == nil {
		t.Error("no error")
	}
}

func TestReadLongValues(t *testing.T) {
	t.Parallel()
	_, results, err := run(t, input(), [][2]string{
		{"read_page", `{"name":"browser","offset":20000}`},
		{"read_page", `{"name":"nothing"}`},
		{"read_journal", `{"key":"a","offset":2000}`},
		{"list_files", `{}`},
		{"read_file", `{"path":"out/a.txt","offset":1}`},
		{"read_file", `{"path":"doc.pdf"}`},
		{"read_file", `{"path":"../x"}`},
		{"report", `{"cause":"c","fix":"f","action":"manual"}`},
	})
	if err != nil {
		t.Fatal(err)
	}
	page := "URL: https://example.com/\n" + strings.Repeat("p", chunk+5)
	if results[0] != string([]rune(page)[20000:]) {
		t.Errorf("page = %q", results[0])
	}
	if !strings.Contains(results[1], "browser") {
		t.Errorf("missing page = %q", results[1])
	}
	if results[2] != strings.Repeat("x", 11)+`"` {
		t.Errorf("journal = %q", results[2])
	}
	if results[3] != "doc.pdf\t6\nout/a.txt\t9\n" || results[4] != "いう" ||
		!strings.Contains(results[5], "文章ではない") || !strings.Contains(results[6], "../x") {
		t.Errorf("files = %q", results[3:7])
	}
}

func TestMaterialTruncatesLongValues(t *testing.T) {
	t.Parallel()
	m := material(input())
	for _, want := range []string{"## エラー", `"#old がありません"`, "先頭 2000 文字", "続きは offset 20000 から", "直すときはこれを元にする"} {
		if !strings.Contains(m, want) {
			t.Errorf("material lacks %q:\n%s", want, m)
		}
	}
}

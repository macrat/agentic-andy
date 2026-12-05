package investigate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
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

// fakeLoop は、ツールを順に呼ぶ LLM の真似。calls は [ツール名, 引数] の列。
func fakeLoop(t *testing.T, calls [][2]string, results *[]string) {
	t.Helper()
	shimLoop = func(ctx context.Context, system string, history []shimTurn, tools []shimTool) (string, error) {
		if !strings.Contains(history[0].Text, "#old がありません") {
			t.Errorf("material has no error:\n%s", history[0].Text)
		}
		for _, c := range calls {
			var tool *shimTool
			for i := range tools {
				if tools[i].Name == c[0] {
					tool = &tools[i]
				}
			}
			if tool == nil {
				t.Fatalf("no tool %s", c[0])
			}
			out, err := tool.Run(ctx, json.RawMessage(c[1]))
			if err != nil {
				*results = append(*results, "error: "+err.Error())
				continue
			}
			text, ok := out.(string)
			if !ok {
				b, _ := json.Marshal(out)
				text = string(b)
			}
			*results = append(*results, text)
		}
		return "おわり", nil
	}
	t.Cleanup(func() { shimLoop = nil })
}

// shimLoop を差し替えるので、このパッケージのテストは並べて動かさない。

func TestReportIsCheckedUntilValid(t *testing.T) {
	var results []string
	fakeLoop(t, [][2]string{
		{"read_schema", `{}`},
		{"report", `{"cause":"c","fix":"f","action":"edit"}`},
		{"report", `{"cause":"c","fix":"f","action":"edit","proposal":{"scenario":"#old"}}`},
		{"report", `{"cause":" セレクタが変わった ","fix":"#new にした","action":"edit","proposal":{"scenario":"#new"}}`},
	}, &results)
	r, err := Investigator{}.Run(context.Background(), input())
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
	var results []string
	fakeLoop(t, [][2]string{
		{"report", `{"cause":"c","fix":"f","action":"edit","proposal":{"scenario":"#new"}}`},
		{"report", `{"cause":"c","fix":"f","action":"retry","proposal":{"scenario":"#new"}}`},
	}, &results)
	in := input()
	in.Current = nil
	r, err := Investigator{}.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Action != Retry || r.Proposal != nil || !strings.Contains(results[0], "消されている") {
		t.Errorf("report = %+v, results = %q", r, results)
	}
}

func TestNoReportFails(t *testing.T) {
	var results []string
	fakeLoop(t, nil, &results)
	if _, err := (Investigator{}).Run(context.Background(), input()); err == nil {
		t.Error("no error")
	}
}

func TestReadLongValues(t *testing.T) {
	var results []string
	fakeLoop(t, [][2]string{
		{"read_page", `{"name":"browser","offset":20000}`},
		{"read_page", `{"name":"nothing"}`},
		{"read_journal", `{"key":"a","offset":2000}`},
		{"list_files", `{}`},
		{"read_file", `{"path":"out/a.txt","offset":1}`},
		{"read_file", `{"path":"doc.pdf"}`},
		{"read_file", `{"path":"../x"}`},
		{"report", `{"cause":"c","fix":"f","action":"manual"}`},
	}, &results)
	if _, err := (Investigator{}).Run(context.Background(), input()); err != nil {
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
		!strings.Contains(results[5], "文章ではない") || !strings.HasPrefix(results[6], "error: ") {
		t.Errorf("files = %q", results[3:7])
	}
}

func TestMaterialTruncatesLongValues(t *testing.T) {
	m := material(input())
	for _, want := range []string{"## エラー", `"#old がありません"`, "先頭 2000 文字", "続きは offset 20000 から", "直すときはこれを元にする"} {
		if !strings.Contains(m, want) {
			t.Errorf("material lacks %q:\n%s", want, m)
		}
	}
}

package gui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/secret"
)

type fakeDialogs struct{ path string }

func (f fakeDialogs) Save(string, string) (string, error) { return f.path, nil }
func (f fakeDialogs) Open(string) (string, error)         { return f.path, nil }

func TestService(t *testing.T) {
	a, err := app.Open(app.Options{DataDir: t.TempDir(), Secrets: &secret.Memory{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	file := filepath.Join(t.TempDir(), "task.json")
	s := &Service{a: a, files: fakeDialogs{file}}

	st, _ := s.State()
	if !st.SetupNeeded {
		t.Fatal("LLM を選ぶ前は初回セットアップを出す")
	}
	res, err := s.SaveTask("", app.TaskSpec{Title: "x", Scenario: json.RawMessage(`{"steps": [{"id": "a", "op": "nope"}]}`)})
	if err != nil || res.Problems == nil || !strings.Contains(res.Problems.Errors[0].Message, "nope") {
		t.Fatalf("エラーを返さない: %+v %v", res, err)
	}
	res, err = s.SaveTask("", app.TaskSpec{Title: "x", Scenario: json.RawMessage(`{"steps": []}`)})
	if err != nil || res.Task.ActiveVersion != 1 {
		t.Fatalf("人が作ったタスクがすぐ有効にならない: %+v %v", res, err)
	}
	if ok, err := s.ExportTask(res.Task.ID); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	imp, err := s.ImportTask()
	if err != nil || imp.Approval == "" {
		t.Fatal("インポートしたタスクが承認を待たない", err)
	}
	if err := s.SaveSettings(app.Settings{ArtifactDays: 1, RunDays: 1}, map[string]string{"x": "key"}); err != nil {
		t.Fatal(err)
	}
	v, _ := s.Settings()
	if len(v.Keys) != 0 {
		t.Fatal(v.Keys)
	}
}

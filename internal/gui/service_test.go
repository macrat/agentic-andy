package gui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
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

	// 足した LLM の接続先につながらなければ、保存したうえで、そのことを示す。
	llmSrv := httptest.NewServer(fakeai.NewOpenAI())
	defer llmSrv.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	conns := []engine.Connection{{Name: "local", Provider: "openai-compatible", BaseURL: llmSrv.URL + "/v1"}}
	if err := s.SaveSettings(app.Settings{ArtifactDays: 1, RunDays: 1, Connections: conns}, nil); err != nil {
		t.Fatal(err)
	}
	conns = append(conns, engine.Connection{Name: "down", Provider: "openai-compatible", BaseURL: down.URL + "/v1"})
	err = s.SaveSettings(app.Settings{ArtifactDays: 1, RunDays: 1, Connections: conns}, nil)
	if err == nil || !strings.Contains(err.Error(), "保存しました") || !strings.Contains(err.Error(), "接続 down") || strings.Contains(err.Error(), "接続 local") {
		t.Fatal(err)
	}
	if v, _ := s.Settings(); len(v.Settings.Connections) != 2 {
		t.Fatal("つながらない接続先が保存されない", v.Settings.Connections)
	}
}

package gui

import (
	"encoding/json"
	"errors"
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

// lockedKeychain は、読めない OS のキーチェーン(鍵のかかった macOS のキーチェーンなど)。
type lockedKeychain struct{ secret.Memory }

func (*lockedKeychain) Get(string) (string, error) {
	return "", errors.New("キーチェーンに鍵がかかっています")
}
func (*lockedKeychain) Delete(string) error {
	return errors.New("キーチェーンに鍵がかかっています")
}

// キーチェーンを読めなくても設定の画面は開け、確かめられなかった接続にエラーを添える。
// 消した接続の API キーを消せなければ、設定は保存したうえでそのことを返す。
func TestSettingsWithLockedKeychain(t *testing.T) {
	a, err := app.Open(app.Options{DataDir: t.TempDir(), Secrets: &lockedKeychain{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := &Service{a: a}
	conns := []engine.Connection{{Name: "jev", Provider: "typesafe"}}
	if err := s.SaveSettings(app.Settings{ArtifactDays: 1, RunDays: 1, Connections: conns}, nil); err != nil {
		t.Fatal(err)
	}
	v, err := s.Settings()
	if err != nil || !strings.Contains(v.KeyErrors["jev"], "鍵がかかっています") || v.Keys["jev"] {
		t.Fatalf("設定の画面: %+v %v", v, err)
	}
	err = s.SaveSettings(app.Settings{ArtifactDays: 2, RunDays: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "設定は保存しましたが、消した接続 jev の API キーを消せません") {
		t.Fatalf("消せない API キー: %v", err)
	}
	if st, _ := a.Settings(); st.ArtifactDays != 2 {
		t.Fatalf("設定を保存していない: %+v", st)
	}
}

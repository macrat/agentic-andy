package gui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/secret"
	"github.com/macrat/agentic-andy/internal/store"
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

	st := s.State()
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
	v := s.Settings()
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
	if v := s.Settings(); len(v.Settings.Connections) != 2 {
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
	v := s.Settings()
	if !strings.Contains(v.KeyErrors["jev"], "鍵がかかっています") || v.Keys["jev"] {
		t.Fatalf("設定の画面: %+v", v)
	}
	err = s.SaveSettings(app.Settings{ArtifactDays: 2, RunDays: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "設定は保存しましたが、消した接続 jev の API キーを消せません") {
		t.Fatalf("消せない API キー: %v", err)
	}
	if st, _ := a.Settings(); st.ArtifactDays != 2 {
		t.Fatalf("設定を保存していない: %+v", st)
	}
}

// 保存した設定を読めなくても、画面は開け、設定を保存し直して直せる。
func TestUnreadableSettings(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting("settings", map[string]any{"runDays": "30"}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	a, err := app.Open(app.Options{DataDir: dir, Secrets: &secret.Memory{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := &Service{a: a}
	if st := s.State(); st.SetupNeeded || !strings.Contains(st.SettingsProblem, "設定を読めません") {
		t.Fatalf("%+v", st)
	}
	v := s.Settings()
	if !strings.Contains(v.Problem, "設定を読めません") || v.RunDays != 30 {
		t.Fatalf("%+v", v)
	}
	if err := s.SaveSettings(*v.Settings, nil); err == nil || !strings.Contains(err.Error(), "設定は保存しましたが") {
		t.Fatal(err) // 前の接続の API キーを消せたかはわからないので、そのことを知らせる
	}
	if st := s.State(); st.SettingsProblem != "" || !st.SetupNeeded {
		t.Fatalf("保存し直しても直りません: %+v", st)
	}
}

// callAsFrontend は、画面が JSON で送った引数を、Wails と同じく引数ごとに json.Unmarshal して Service のメソッドを呼ぶ。
// 画面のテストは Go を通らないので、画面から送る形(null など)はここで確かめる。
func callAsFrontend(t *testing.T, s *Service, method, args string) error {
	t.Helper()
	m := reflect.ValueOf(s).MethodByName(method)
	if !m.IsValid() || m.Type().NumOut() == 0 {
		t.Fatalf("Service に、エラーを返すメソッド %s がありません", method)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(args), &raw); err != nil {
		t.Fatalf("%s の引数 %s: %v", method, args, err)
	}
	if len(raw) != m.Type().NumIn() {
		t.Fatalf("%s の引数は %d 個ですが、%d 個渡しました", method, m.Type().NumIn(), len(raw))
	}
	in := make([]reflect.Value, len(raw))
	for i, r := range raw {
		p := reflect.New(m.Type().In(i))
		if err := json.Unmarshal(r, p.Interface()); err != nil {
			t.Fatalf("%s の引数 %d: %v", method, i, err)
		}
		in[i] = p.Elem()
	}
	out := m.Call(in)
	if err, _ := out[len(out)-1].Interface().(error); err != nil {
		return err
	}
	return nil
}

// 承認カードで直さずに押すと、画面は直したシナリオの代わりに null を送る。
func TestDecideAsTheFrontendSendsIt(t *testing.T) {
	a, err := app.Open(app.Options{DataDir: t.TempDir(), Secrets: &secret.Memory{}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s := &Service{a: a}
	res, err := a.SaveTask(app.AuthorAI, "", app.TaskSpec{Title: "x", Scenario: json.RawMessage(`{"steps": [{"id": "a", "op": "store.set", "args": {"key": "k", "value": 1}}]}`)})
	if err != nil || res.Approval == "" {
		t.Fatalf("%+v %v", res, err)
	}
	if err := callAsFrontend(t, s, "Decide", `["`+res.Approval+`", "approve", null]`); err != nil {
		t.Fatal(err)
	}
}

// エクスポートで勧めるファイル名には、どの OS でもファイル名に使えない文字を入れない。
func TestExportFileName(t *testing.T) {
	for title, want := range map[string]string{"日報/週報": "日報_週報", `a:b*c?"<>|\d`: "a_b_c______d", " ..": "task", "応募の送信": "応募の送信", "con": "_con", "COM1.x": "_COM1.x", "COM10": "COM10",
		"CON .x": "_CON .x", "COM¹": "_COM¹", "conin$": "_conin$"} {
		if got := fileName(title); got != want {
			t.Errorf("%q: %q(期待は %q)", title, got, want)
		}
	}
	// 長いタイトルは、文字の途中で切らずに、拡張子を足してもファイル名の上限に収まる長さにする。
	if got := fileName(strings.Repeat("日", 200)); len(got) > maxFileName || !utf8.ValidString(got) {
		t.Errorf("%d バイト: %q", len(got), got)
	}
}

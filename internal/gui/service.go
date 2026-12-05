package gui

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// Service は画面から呼ぶ Go のメソッド。画面はこれだけを通して App を操作する。
// 秘密情報と API キーの値は受け取るだけで、返すメソッドはない。
type Service struct {
	a *app.App
	// files はファイルを選ぶダイアログ(テストでは差し替える)。
	files fileDialogs
}

type fileDialogs interface {
	Save(title, filename string) (string, error)
	Open(title string) (string, error)
}

// State は画面の全体の状態。
type State struct {
	SetupNeeded bool `json:"setupNeeded"`
	Paused      bool `json:"paused"`
	Thinking    bool `json:"thinking"`
}

func (s *Service) State() (*State, error) {
	st, err := s.a.Settings()
	if err != nil {
		return nil, err
	}
	return &State{SetupNeeded: st.Coordinator == "", Paused: st.Paused, Thinking: s.a.Thinking()}, nil
}

// SettingsView は設定画面の内容。API キーは保存されているかだけを示す。
type SettingsView struct {
	*app.Settings
	Keys      map[string]bool `json:"keys"`
	Providers []string        `json:"providers"`
}

func (s *Service) Settings() (*SettingsView, error) {
	st, err := s.a.Settings()
	if err != nil {
		return nil, err
	}
	v := &SettingsView{Settings: st, Keys: map[string]bool{}, Providers: app.Providers}
	for _, c := range st.Connections {
		v.Keys[c.Name] = s.a.HasConnectionKey(c.Name)
	}
	return v, nil
}

// SaveSettings は設定を保存する。keys は入力された API キー(空の接続は変えない)。
func (s *Service) SaveSettings(st app.Settings, keys map[string]string) error {
	if err := s.a.SaveSettings(&st); err != nil {
		return err
	}
	for _, c := range st.Connections {
		if key := keys[c.Name]; key != "" {
			if err := s.a.SetConnectionKey(c.Name, key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) SetPaused(paused bool) error { return s.a.SetPaused(paused) }

func (s *Service) Secrets() ([]store.SecretRef, error) { return s.a.DB.Secrets() }
func (s *Service) SetSecret(origin, name, value string) error {
	return s.a.SetSecret(origin, name, value)
}
func (s *Service) DeleteSecret(origin, name string) error { return s.a.DeleteSecret(origin, name) }

func (s *Service) Tasks() ([]*app.TaskView, error)       { return s.a.TaskViews() }
func (s *Service) Task(id string) (*app.TaskView, error) { return s.a.TaskView(id) }

// Check はシナリオを確かめる(編集中に誤りを示すため)。
func (s *Service) Check(scenarioJSON string, triggers []app.Trigger) *scenario.Report {
	_, r := s.a.Check(json.RawMessage(scenarioJSON), triggers)
	return r
}

// SaveTaskResult は SaveTask の結果。シナリオに誤りがあれば Problems に入り、保存しない。
type SaveTaskResult struct {
	*app.SaveResult
	Problems *scenario.Report `json:"problems,omitempty"`
}

// SaveTask は人が編集したタスクを保存する(id が空なら作る)。人の編集は承認を待たない。
func (s *Service) SaveTask(id string, title, description, scenarioJSON string, triggers []app.Trigger, browserVisible bool) (*SaveTaskResult, error) {
	res, err := s.a.SaveTask(app.AuthorHuman, id, app.TaskSpec{Title: title, Description: description,
		Scenario: json.RawMessage(scenarioJSON), Triggers: triggers, BrowserVisible: browserVisible})
	var pe *app.ProblemsError
	if errors.As(err, &pe) {
		return &SaveTaskResult{Problems: pe.Report}, nil
	}
	if err != nil {
		return nil, err
	}
	return &SaveTaskResult{SaveResult: res}, nil
}

func (s *Service) SetEnabled(id string, enabled bool) error {
	_, err := s.a.SetEnabled(app.AuthorHuman, id, enabled)
	return err
}

func (s *Service) DeleteTask(id string) error {
	_, err := s.a.DeleteTask(app.AuthorHuman, id)
	return err
}

func (s *Service) RunTask(id string) (*store.Run, error) {
	return s.a.StartTask(id, map[string]any{"type": "manual"}, "")
}

// ExportTask はタスクをファイルに書き出す。選ぶのをやめたら false。
func (s *Service) ExportTask(id string) (bool, error) {
	t, err := s.a.DB.Task(id)
	if err != nil {
		return false, err
	}
	b, err := s.a.Export(id)
	if err != nil {
		return false, err
	}
	path, err := s.files.Save("タスクをエクスポート", t.Title+".json")
	if err != nil || path == "" {
		return false, err
	}
	return true, os.WriteFile(path, b, 0o600)
}

// ImportTask はファイルからタスクを取り込む。取り込んだタスクは承認を待つ。選ぶのをやめたら nil。
func (s *Service) ImportTask() (*app.SaveResult, error) {
	path, err := s.files.Open("タスクをインポート")
	if err != nil || path == "" {
		return nil, err
	}
	return s.a.ImportFile(path)
}

func (s *Service) Runs(taskID string, limit int) ([]*store.Run, error) {
	runs, err := s.a.DB.Runs(taskID, limit)
	for _, r := range runs {
		r.Scenario = nil
	}
	if runs == nil {
		runs = []*store.Run{}
	}
	return runs, err
}

func (s *Service) Run(id string) (*app.RunView, error) { return s.a.RunView(id) }
func (s *Service) CancelRun(id string) error           { return s.a.Cancel(id) }
func (s *Service) ResumeRun(id string) error           { return s.a.Resume(id) }

// Chat はチャットの発言を古い順に返す。before が 0 でなければ、それより前のもの。
func (s *Service) Chat(before int64) ([]*store.ChatMessage, error) {
	msgs, err := s.a.DB.Chat(before, 100)
	if msgs == nil {
		msgs = []*store.ChatMessage{}
	}
	return msgs, err
}

func (s *Service) SendChat(text string, files []app.Attachment) error { return s.a.Chat(text, files) }

func (s *Service) Approval(id string) (*app.ApprovalView, error) { return s.a.ApprovalView(id) }
func (s *Service) Decide(id, decision string) error              { return s.a.Decide(id, decision) }
func (s *Service) DecideFailure(runID, decision string) error {
	return s.a.DecideFailure(runID, decision)
}

func (s *Service) SecretRequest(id string) (*store.SecretRequest, error) {
	return s.a.DB.SecretRequest(id)
}
func (s *Service) SubmitSecret(id, value string) error { return s.a.SubmitSecret(id, value) }

// SaveArtifact はアーティファクト(チャットの添付など)をファイルに保存する。
func (s *Service) SaveArtifact(name string) (bool, error) {
	b, err := s.a.DB.ArtifactRead(name)
	if err != nil {
		return false, err
	}
	path, err := s.files.Save("ファイルを保存", baseName(name))
	if err != nil || path == "" {
		return false, err
	}
	return true, os.WriteFile(path, b, 0o600)
}

func baseName(name string) string {
	for i := len(name) - 1; i >= 0; i-- {
		if name[i] == '/' {
			return name[i+1:]
		}
	}
	return name
}

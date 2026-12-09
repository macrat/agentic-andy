package gui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/llm"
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
	// SettingsProblem は、設定を読めないときのエラー(設定画面で保存し直せば直る)。
	SettingsProblem string `json:"settingsProblem,omitempty"`
}

func (s *Service) State() *State {
	v := &State{Thinking: s.a.Thinking()}
	if st, err := s.a.Settings(); err != nil {
		v.SettingsProblem = settingsProblem(err)
	} else {
		v.SetupNeeded = st.Coordinator == ""
	}
	// 一時停止しているかを読めなければ、スケジュールも止まっている(そのエラーはスケジューラーが知らせる)。
	paused, err := s.a.Paused()
	v.Paused = paused || err != nil
	return v
}

func settingsProblem(err error) string {
	return "設定を読めません。設定を保存し直すと直ります: " + err.Error()
}

// SettingsView は設定画面の内容。API キーは保存されているかだけを示す。
type SettingsView struct {
	*app.Settings
	Keys map[string]bool `json:"keys"`
	// KeyErrors は、API キーが保存されているかを OS のキーチェーンで確かめられなかった接続と、そのエラー。
	KeyErrors map[string]string `json:"keyErrors,omitempty"`
	// Providers は接続先に選べるもの、LLMProviders はそのうち LLM のもの。
	Providers    []string `json:"providers"`
	LLMProviders []string `json:"llmProviders"`
	// Problem は、保存した設定を読めないときのエラー(そのときは、保存し直せるよう、まだ保存していないときの設定を示す)。
	Problem string `json:"problem,omitempty"`
}

func (s *Service) Settings() *SettingsView {
	st, err := s.a.Settings()
	v := &SettingsView{Settings: st, Keys: map[string]bool{}, Providers: app.Providers, LLMProviders: llm.Providers}
	if err != nil {
		v.Settings, v.Problem = app.DefaultSettings(), settingsProblem(err)
	}
	for _, c := range v.Settings.Connections {
		has, err := s.a.HasConnectionKey(c.Name)
		if err != nil {
			if v.KeyErrors == nil {
				v.KeyErrors = map[string]string{}
			}
			v.KeyErrors[c.Name] = err.Error()
		}
		v.Keys[c.Name] = has
	}
	return v
}

// SaveSettings は設定を保存する。keys は入力された API キー(空の接続は変えない)。
// 足したか変えた LLM の接続先には問い合わせ、つながらなければ、保存したうえでエラーを返す。
func (s *Service) SaveSettings(st app.Settings, keys map[string]string) error {
	old, err := s.a.Settings()
	if err != nil {
		old = &app.Settings{} // 読めなければ、すべての接続を変えたものとして問い合わせる(読めないことは SaveSettings が返す)
	}
	var saved *app.SavedButError
	saveErr := s.a.SaveSettings(&st)
	if saveErr != nil && !errors.As(saveErr, &saved) {
		return saveErr
	}
	// 保存できなかった API キーがあっても、ほかの接続のキーは保存して確かめる。
	var changed []string
	var keyErrs []error
	for _, c := range st.Connections {
		keySaved := false
		if key := keys[c.Name]; key != "" {
			if err := s.a.SetConnectionKey(c.Name, key); err != nil {
				keyErrs = append(keyErrs, fmt.Errorf("接続 %s の API キーを保存できません: %w", c.Name, err))
			} else {
				keySaved = true
			}
		}
		if keySaved || !slices.Contains(old.Connections, c) {
			changed = append(changed, c.Name)
		}
	}
	errs := append([]error{saveErr}, keyErrs...)
	if err := s.a.CheckConnections(changed); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs[1:]...); err != nil && saveErr == nil {
		return fmt.Errorf("設定は保存しました。%w", err)
	}
	return errors.Join(errs...)
}

func (s *Service) SetPaused(paused bool) error { return s.a.SetPaused(paused) }

// Alerts と DismissAlerts は、andy.db に書けないなどでチャットに出せなかった知らせ。閉じるのは画面で見せたものだけ。
func (s *Service) Alerts() []string             { return s.a.Alerts() }
func (s *Service) DismissAlerts(texts []string) { s.a.DismissAlerts(texts) }

func (s *Service) Secrets() ([]store.SecretRef, error) { return s.a.Secrets() }
func (s *Service) SetSecret(origin, name, value string) error {
	return s.a.SetSecret(origin, name, value)
}
func (s *Service) DeleteSecret(origin, name string) error { return s.a.DeleteSecret(origin, name) }

func (s *Service) Tasks() ([]*app.TaskRow, error)        { return s.a.TaskRows() }
func (s *Service) Task(id string) (*app.TaskView, error) { return s.a.TaskView(id) }

// Check はシナリオを確かめる(編集中にエラーを示すため)。
func (s *Service) Check(scen json.RawMessage, triggers []app.Trigger) *scenario.Report {
	_, r := s.a.Check(scen, triggers)
	return r
}

// SaveTaskResult は SaveTask の結果。シナリオにエラーがあれば Problems に入り、保存しない。
type SaveTaskResult struct {
	*app.SaveResult
	Problems *scenario.Report `json:"problems,omitempty"`
}

// SaveTask は人が編集したタスクを保存する(id が空なら作る)。人の編集は承認を待たない。
func (s *Service) SaveTask(id string, spec app.TaskSpec) (*SaveTaskResult, error) {
	res, err := s.a.SaveTask(app.AuthorHuman, id, spec)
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
	return s.a.StartTask(id, app.RunTrigger{Type: app.TriggerManual}, "")
}

// ExportTask はタスクをファイルに書き出す。選ぶのをやめたら false。
func (s *Service) ExportTask(id string) (bool, error) {
	title, b, err := s.a.Export(id)
	if err != nil {
		return false, err
	}
	file, err := s.files.Save("タスクをエクスポート", fileName(title)+".json")
	if err != nil || file == "" {
		return false, err
	}
	return true, os.WriteFile(file, b, 0o600)
}

// fileName は、タイトルをどの OS でもファイル名に使える形にする(使えない文字は「_」にする)。
func fileName(title string) string {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, title)
	// ファイル名の長さの上限(多くの OS で 255 バイト)に、拡張子を足しても収まるようにする。
	for len(name) > maxFileName {
		_, n := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-n]
	}
	if name = strings.Trim(name, " ."); name == "" {
		return "task"
	}
	// Windows で装置の名前になっているもの(CON、COM1、COM¹、CONIN$ など。後ろの空白と拡張子は見ない)は、ファイル名に使えない。
	base, _, _ := strings.Cut(strings.ToUpper(name), ".")
	base = strings.TrimRight(base, " ")
	if slices.Contains([]string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}, base) || deviceNumber(base, "COM") || deviceNumber(base, "LPT") {
		name = "_" + name
	}
	return name
}

// maxFileName は、拡張子を除いたファイル名の長さ(バイト)の上限。
const maxFileName = 200

// deviceNumber は、name が prefix に 0〜9 か ¹²³ を付けた装置の名前か。
func deviceNumber(name, prefix string) bool {
	n, ok := strings.CutPrefix(name, prefix)
	return ok && utf8.RuneCountInString(n) == 1 && strings.ContainsAny(n, "0123456789¹²³")
}

// ImportTask はファイルからタスクを取り込む。取り込んだタスクは承認を待つ。選ぶのをやめたら nil。
func (s *Service) ImportTask() (*app.SaveResult, error) {
	file, err := s.files.Open("タスクをインポート")
	if err != nil || file == "" {
		return nil, err
	}
	return s.a.ImportFile(file)
}

func (s *Service) Runs(taskID string, limit int) ([]*store.Run, error) {
	return s.a.Runs(taskID, limit)
}

func (s *Service) Run(id string) (*app.RunView, error) { return s.a.RunView(id) }
func (s *Service) CancelRun(id string) error           { return s.a.Cancel(id) }

// RunEvents は実行の記録のうち、番号が after より後のもの(実行中に増えた分を読むため)。
func (s *Service) RunEvents(id string, after int) ([]store.Event, error) {
	return s.a.RunEvents(id, after)
}
func (s *Service) ResumeRun(id string) error { return s.a.Resume(id) }

// Chat はチャットの発言を古い順に返す。before が 0 でなければ、それより前のもの。
func (s *Service) Chat(before int64) ([]*store.ChatMessage, error) {
	return s.a.ChatMessages(before, 100)
}

func (s *Service) ChatSeen() (int64, error)                           { return s.a.ChatSeen() }
func (s *Service) SetChatSeen(id int64) error                         { return s.a.SetChatSeen(id) }
func (s *Service) SendChat(text string, files []app.Attachment) error { return s.a.Chat(text, files) }

func (s *Service) Approval(id string) (*app.ApprovalView, error) { return s.a.ApprovalView(id) }
func (s *Service) Decide(id, decision string, edited json.RawMessage) error {
	return s.a.Decide(id, decision, edited)
}
func (s *Service) DecideFailure(runID, decision string) error {
	return s.a.DecideFailure(runID, decision)
}

func (s *Service) SecretRequest(id string) (*store.SecretRequest, error) {
	return s.a.SecretRequest(id)
}
func (s *Service) SubmitSecret(id, value string) error { return s.a.SubmitSecret(id, value) }

// SaveArtifact はアーティファクト(チャットの添付など)をファイルに保存する。
func (s *Service) SaveArtifact(name string) (bool, error) {
	b, err := s.a.ReadArtifact(name)
	if err != nil {
		return false, err
	}
	file, err := s.files.Save("ファイルを保存", path.Base(name))
	if err != nil || file == "" {
		return false, err
	}
	return true, os.WriteFile(file, b, 0o600)
}

package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// Trigger はタスクを起動するきっかけ。
type Trigger struct {
	Type string `json:"type"` // schedule, folder
	// Cron は schedule の時刻(分 時 日 月 曜日、ローカル時刻)。
	Cron string `json:"cron,omitempty"`
	// Folder は folder の監視するフォルダ(絶対パス)。置かれたファイルを 1 つずつ渡す。
	Folder string `json:"folder,omitempty"`
}

const (
	TriggerSchedule = "schedule"
	TriggerFolder   = "folder"
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func (t Trigger) validate() error {
	switch t.Type {
	case TriggerSchedule:
		if _, err := cronParser.Parse(t.Cron); err != nil {
			return fmt.Errorf("スケジュール %q を読めません: %v", t.Cron, err)
		}
	case TriggerFolder:
		if !filepath.IsAbs(t.Folder) {
			return fmt.Errorf("監視するフォルダ %q は絶対パスで書いてください", t.Folder)
		}
	default:
		return fmt.Errorf("起動のきっかけ %q はありません(schedule か folder)", t.Type)
	}
	return nil
}

// Next は schedule の次の時刻。
func (t Trigger) Next(after time.Time) (time.Time, bool) {
	if t.Type != TriggerSchedule {
		return time.Time{}, false
	}
	s, err := cronParser.Parse(t.Cron)
	if err != nil {
		return time.Time{}, false
	}
	return s.Next(after), true
}

// SrcFolder は監視フォルダから受け取るファイルの出どころ。
func SrcFolder(path string) string { return "folder:" + path }

// triggerType は $trigger の型。
var triggerType = scenario.TObject(map[string]*scenario.Type{
	"type": scenario.TString,
	"time": scenario.Union(scenario.TString, scenario.TNull),
	"file": scenario.Union(scenario.TString, scenario.TNull),
	"name": scenario.Union(scenario.TString, scenario.TNull),
})

// TaskSpec はタスクの中身。
type TaskSpec struct {
	Title          string          `json:"title"`
	Description    string          `json:"description"`
	Scenario       json.RawMessage `json:"scenario"`
	Triggers       []Trigger       `json:"triggers"`
	BrowserVisible bool            `json:"browserVisible,omitempty"`
}

// Check はシナリオと起動のきっかけを確かめ、読むもの・送るものを洗い出す。誤りは Report.Errors に入る。
func (a *App) Check(raw json.RawMessage, triggers []Trigger) (*scenario.Scenario, *scenario.Report) {
	s, err := scenario.Parse(raw)
	if err != nil {
		return nil, &scenario.Report{Errors: []scenario.Problem{{Message: err.Error()}}}
	}
	var folders []string
	for _, t := range triggers {
		if t.Type == TriggerFolder {
			folders = append(folders, SrcFolder(filepath.Clean(t.Folder)))
		}
	}
	trig := scenario.Value{Type: triggerType, Sources: append([]string{scenario.SrcTrigger}, folders...)}
	r := scenario.Check(s, a.Ops, scenario.CheckOptions{Vars: map[string]scenario.Value{scenario.TriggerVar: trig}, Files: folders})
	for _, t := range triggers {
		if err := t.validate(); err != nil {
			r.Errors = append(r.Errors, scenario.Problem{Message: err.Error()})
		}
	}
	for _, f := range folders {
		r.Reads = append(r.Reads, scenario.Read{Source: f, Type: scenario.TString})
	}
	sort.Slice(r.Reads, func(i, j int) bool { return r.Reads[i].Source < r.Reads[j].Source })
	return s, r
}

// 変更した人。
const (
	AuthorHuman  = "human"
	AuthorAI     = "ai"
	AuthorImport = "import"
)

// ProblemsError は静的チェックの誤り。
type ProblemsError struct{ Report *scenario.Report }

func (e *ProblemsError) Error() string {
	return "シナリオに誤りがあります:\n" + e.Report.Err().Error()
}

// SaveResult は SaveTask の結果。
type SaveResult struct {
	Task *store.Task `json:"task"`
	// Approval は承認が要るときの承認待ちの ID。承認されるまで、このバージョンは動かない。
	Approval string `json:"approval,omitempty"`
}

// SaveTask はタスクを作る(id が空のとき)か変える。人が書いたものはすぐ有効になる。
// AI が登録したもの・インポートしたものと、AI の変更で読むもの・送り先と送るデータの組み合わせが変わったものは承認を待つ。
func (a *App) SaveTask(author, id string, spec TaskSpec) (*SaveResult, error) {
	if strings.TrimSpace(spec.Title) == "" {
		return nil, errors.New("タイトルが空です")
	}
	if spec.Triggers == nil {
		spec.Triggers = []Trigger{}
	}
	_, report := a.Check(spec.Scenario, spec.Triggers)
	if !report.OK() {
		return nil, &ProblemsError{report}
	}
	scen, err := indentJSON(spec.Scenario)
	if err != nil {
		return nil, err
	}
	v := &store.Version{Scenario: scen, Triggers: mustJSON(spec.Triggers), Report: mustJSON(report),
		Signature: report.Signature(), Author: author, Status: store.VersionActive}
	var res SaveResult
	if id == "" {
		if author != AuthorHuman {
			v.Status = store.VersionPending
		}
		t := &store.Task{ID: store.NewID("t"), Title: spec.Title, Description: spec.Description, Enabled: true, BrowserVisible: spec.BrowserVisible}
		if err := a.DB.CreateTask(t, v); err != nil {
			return nil, err
		}
		res.Task = t
	} else {
		t, err := a.DB.Task(id)
		if err != nil {
			return nil, err
		}
		t.Title, t.Description, t.BrowserVisible = spec.Title, spec.Description, spec.BrowserVisible
		if err := a.DB.UpdateTaskInfo(t); err != nil {
			return nil, err
		}
		if author != AuthorHuman {
			cur, err := a.DB.Version(id, t.ActiveVersion)
			if errors.Is(err, store.ErrNotFound) || (err == nil && cur.Signature != v.Signature) {
				v.Status = store.VersionPending
			} else if err != nil {
				return nil, err
			}
		}
		v.TaskID = id
		if err := a.DB.AddVersion(v); err != nil {
			return nil, err
		}
		res.Task = t
	}
	// 新しいバージョンができたら、前の承認待ちは意味を失う。
	if err := a.supersede(res.Task.ID, store.ApprovalTask); err != nil {
		return nil, err
	}
	if v.Status == store.VersionPending {
		ap, err := a.requestApproval(store.ApprovalTask, res.Task.ID, v.Version, nil)
		if err != nil {
			return nil, err
		}
		res.Approval = ap
	} else {
		a.versionActivated(res.Task.ID)
	}
	res.Task, _ = a.DB.Task(res.Task.ID)
	a.Bus.Publish(TopicTasks, res.Task.ID)
	return &res, nil
}

func indentJSON(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.MarshalIndent(v, "", "  ")
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// SetEnabled はタスクを有効・無効にする。AI が無効にするときは承認を待つ。
func (a *App) SetEnabled(author, id string, enabled bool) (approval string, err error) {
	if _, err := a.DB.Task(id); err != nil {
		return "", err
	}
	if author == AuthorAI && !enabled {
		return a.requestApproval(store.ApprovalDisable, id, 0, nil)
	}
	if err := a.DB.SetEnabled(id, enabled); err != nil {
		return "", err
	}
	a.Bus.Publish(TopicTasks, id)
	return "", nil
}

// DeleteTask はタスクを消す。AI が消すときは承認を待つ。
func (a *App) DeleteTask(author, id string) (approval string, err error) {
	if _, err := a.DB.Task(id); err != nil {
		return "", err
	}
	if author == AuthorAI {
		return a.requestApproval(store.ApprovalDelete, id, 0, nil)
	}
	a.cancelTaskRuns(id)
	if err := a.DB.DeleteTask(id); err != nil {
		return "", err
	}
	a.Bus.Publish(TopicTasks, id)
	return "", nil
}

// TaskView は画面や CLI に出すタスクの姿。
type TaskView struct {
	*store.Task
	Active   *VersionView `json:"active,omitempty"`
	Pending  *VersionView `json:"pending,omitempty"`
	Approval string       `json:"approval,omitempty"`
	NextRun  *time.Time   `json:"nextRun,omitempty"`
	LastRun  *store.Run   `json:"lastRun,omitempty"`
	Running  int          `json:"running"`
	Waiting  []time.Time  `json:"waiting"`
}

// VersionView はバージョンと、その静的チェックの結果。
type VersionView struct {
	*store.Version
	Triggers []Trigger `json:"triggers"`
}

func versionView(v *store.Version) *VersionView {
	if v == nil {
		return nil
	}
	vv := &VersionView{Version: v}
	_ = json.Unmarshal(v.Triggers, &vv.Triggers)
	return vv
}

func (a *App) TaskView(id string) (*TaskView, error) {
	t, err := a.DB.Task(id)
	if err != nil {
		return nil, err
	}
	v := &TaskView{Task: t, Waiting: []time.Time{}}
	if t.ActiveVersion > 0 {
		av, err := a.DB.Version(id, t.ActiveVersion)
		if err != nil {
			return nil, err
		}
		v.Active = versionView(av)
		if t.Enabled {
			now := time.Now()
			for _, tr := range v.Active.Triggers {
				if n, ok := tr.Next(now); ok && (v.NextRun == nil || n.Before(*v.NextRun)) {
					v.NextRun = &n
				}
			}
		}
	}
	pv, err := a.DB.PendingVersion(id)
	if err != nil {
		return nil, err
	}
	v.Pending = versionView(pv)
	if pv != nil {
		v.Approval, _ = a.DB.PendingApproval(id, store.ApprovalTask)
	}
	last, err := a.DB.Runs(id, 1)
	if err != nil {
		return nil, err
	}
	if len(last) > 0 {
		v.LastRun = last[0]
	}
	open, err := a.DB.OpenRuns(id)
	if err != nil {
		return nil, err
	}
	for _, r := range open {
		switch r.Status {
		case store.RunRunning:
			v.Running++
		case store.RunWaiting:
			if r.WaitUntil != nil {
				v.Waiting = append(v.Waiting, *r.WaitUntil)
			}
		}
	}
	return v, nil
}

func (a *App) TaskViews() ([]*TaskView, error) {
	ts, err := a.DB.Tasks()
	if err != nil {
		return nil, err
	}
	out := []*TaskView{}
	for _, t := range ts {
		v, err := a.TaskView(t.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// exportFormat はエクスポートしたファイルの印。
const exportFormat = "agentic-andy-task"

type exported struct {
	Format string `json:"format"`
	TaskSpec
}

// Export はタスクを JSON にする。秘密情報の値は入らない(シナリオは名前で参照するだけ)。
func (a *App) Export(id string) ([]byte, error) {
	t, err := a.DB.Task(id)
	if err != nil {
		return nil, err
	}
	if t.ActiveVersion == 0 {
		return nil, errors.New("承認済みのバージョンがないタスクはエクスポートできません")
	}
	v, err := a.DB.Version(id, t.ActiveVersion)
	if err != nil {
		return nil, err
	}
	e := exported{Format: exportFormat, TaskSpec: TaskSpec{Title: t.Title, Description: t.Description, Scenario: v.Scenario, BrowserVisible: t.BrowserVisible}}
	_ = json.Unmarshal(v.Triggers, &e.Triggers)
	return json.MarshalIndent(e, "", "  ")
}

// Import はエクスポートしたタスクを新しいタスクとして取り込む。承認されるまで動かない。
func (a *App) Import(data []byte) (*SaveResult, error) {
	var e exported
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, fmt.Errorf("タスクのファイルを読めません: %w", err)
	}
	if e.Format != exportFormat {
		return nil, errors.New("Agentic Andy のタスクのファイルではありません")
	}
	return a.SaveTask(AuthorImport, "", e.TaskSpec)
}

// ImportFile はファイルからタスクを取り込む。
func (a *App) ImportFile(path string) (*SaveResult, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return a.Import(b)
}

// taskTitle はタスクのタイトル。読めなければ ID。
func (a *App) taskTitle(id string) string {
	if t, err := a.DB.Task(id); err == nil {
		return t.Title
	}
	return id
}

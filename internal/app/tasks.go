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

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// Trigger はタスクを起動するきっかけ。
type Trigger struct {
	Type    TriggerType `json:"type"`
	Cron    string      `json:"cron,omitempty" jsonschema:"schedule の時刻(分 時 日 月 曜日、ローカル時刻)"`
	Folder  string      `json:"folder,omitempty" jsonschema:"folder の監視するフォルダの絶対パス。フォルダの直下のファイルを、大きさが変わらなくなってから 1 つずつ渡す(監視を始めたときにすでにあるファイルも渡す。中身が変わったファイルはもう一度渡す。サブフォルダは見ない)。シナリオには作業フォルダへのコピーを渡し、元のファイルは動かさない"`
	Pattern string      `json:"pattern,omitempty" jsonschema:"folder で渡すファイルの名前のパターン(例: *.pdf。* と ? と [ ] が使える。大文字と小文字は区別しない)。省くとすべて。複数の拡張子を渡すときは、同じフォルダのトリガーをパターンごとに分ける"`
}

// source は、監視フォルダのトリガーで受け取るファイルの出どころ。パターンで受け取るファイルが変わるので、パターンも含める
// (パターンを広げる変更も承認を求めるため)。
func (t Trigger) source() string { return scenario.SrcFolder(t.location()) }

// location は監視フォルダ(パターンがあれば、その後ろにパターン)。
func (t Trigger) location() string {
	if t.Pattern == "" {
		return filepath.Clean(t.Folder)
	}
	// Join は「.」や「..」のパターンをパスとして解釈してしまうので、名前のまま後ろに付ける。
	sep := string(filepath.Separator)
	return strings.TrimSuffix(filepath.Clean(t.Folder), sep) + sep + t.Pattern
}

// matches は、監視フォルダのファイルの名前が pattern に当てはまるか(pattern は validate で確かめてある)。
func (t Trigger) matches(name string) bool {
	if t.Pattern == "" {
		return true
	}
	ok, _ := filepath.Match(strings.ToLower(t.Pattern), strings.ToLower(name))
	return ok
}

// TriggerType は起動のきっかけの種類。
type TriggerType string

const (
	TriggerSchedule TriggerType = "schedule"
	TriggerFolder   TriggerType = "folder"
)

func (TriggerType) Enum() []any { return []any{string(TriggerSchedule), string(TriggerFolder)} }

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
		if err := checkPattern(t.Pattern); err != nil {
			return fmt.Errorf("ファイルの名前のパターン %q を読めません: %v", t.Pattern, err)
		}
		if strings.ContainsAny(t.Pattern, `/\`) {
			return fmt.Errorf("ファイルの名前のパターン %q に / と \\ は書けません(監視するのはフォルダの直下のファイルの名前だけです)", t.Pattern)
		}
	default:
		return fmt.Errorf("起動のきっかけ %q はありません(schedule か folder)", t.Type)
	}
	return nil
}

// checkPattern はパターンの全体を確かめる。filepath.Match は、当てはまらないとわかったところから先を確かめないので、
// * で区切った部分([ ] の中の * では区切らない)ごとに確かめる。
func checkPattern(p string) error {
	start, inClass := 0, false
	for i := 0; i <= len(p); i++ {
		if i < len(p) {
			switch p[i] {
			case '[':
				inClass = true
			case ']':
				inClass = false
			}
			if p[i] != '*' || inClass {
				continue
			}
		}
		if _, err := filepath.Match(p[start:i], ""); err != nil {
			return err
		}
		start = i + 1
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
	Scenario       json.RawMessage `json:"scenario" jsonschema:"シナリオ"`
	Triggers       []Trigger       `json:"triggers" jsonschema:"起動のきっかけ"`
	BrowserVisible bool            `json:"browserVisible,omitempty" jsonschema:"ブラウザの画面を出すか(既定は出さない)"`
}

// Check はシナリオと起動のきっかけを確かめ、読むもの・送るものを洗い出す。エラーは Report.Errors に入る。
func (a *App) Check(raw json.RawMessage, triggers []Trigger) (*scenario.Scenario, *scenario.Report) {
	return Check(a.ops, raw, triggers)
}

// Check は、操作の一覧 ops でシナリオと起動のきっかけを確かめる(データフォルダを開かずに使える)。
func Check(ops engine.Catalog, raw json.RawMessage, triggers []Trigger) (*scenario.Scenario, *scenario.Report) {
	s, err := scenario.Parse(raw)
	if err != nil {
		return nil, scenario.ProblemReport(scenario.Problem{Message: err.Error()})
	}
	var folders []string
	for _, t := range triggers {
		if t.Type == TriggerFolder {
			folders = append(folders, t.source())
		}
	}
	trig := scenario.Value{Type: triggerType, Sources: append([]string{scenario.SrcTrigger}, folders...)}
	r := scenario.Check(s, ops, scenario.CheckOptions{Vars: map[string]scenario.Value{scenario.TriggerVar: trig}, Files: folders})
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

// ProblemsError は静的チェックのエラー。
type ProblemsError struct{ Report *scenario.Report }

func (e *ProblemsError) Error() string {
	return "シナリオにエラーがあります:\n" + e.Report.Err().Error()
}

// SaveResult は SaveTask の結果。
type SaveResult struct {
	Task *store.Task `json:"task"`
	// Approval は承認が要るときの承認待ちの ID。承認されるまで、このバージョンは動かない。
	Approval string `json:"approval,omitempty"`
}

// UpdateTask は in.ID のタスクを変える(ツールから変えるとき。id が空なら作らずにエラーにする)。
func (a *App) UpdateTask(author string, in UpdateTaskArgs) (*SaveResult, error) {
	if strings.TrimSpace(in.ID) == "" {
		return nil, errors.New("変えるタスクの id が空です")
	}
	return a.SaveTask(author, in.ID, in.TaskSpec)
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
	s, report := a.Check(spec.Scenario, spec.Triggers)
	if !report.OK() {
		return nil, &ProblemsError{report}
	}
	v := &store.Version{Scenario: s.JSON(), Triggers: mustJSON(spec.Triggers), Report: mustJSON(report),
		Signature: report.Signature(), Author: author, Status: store.VersionActive}
	var t *store.Task
	pending := author != AuthorHuman
	if id != "" {
		var err error
		if t, err = a.db.Task(id); err != nil {
			return nil, err
		}
		if pending {
			cur, err := a.db.Version(id, t.ActiveVersion)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			pending = err != nil || cur.Signature != v.Signature
		}
	}
	if pending {
		v.Status = store.VersionPending
	}
	var res SaveResult
	if t == nil {
		t = &store.Task{ID: store.NewID("t"), Title: spec.Title, Description: spec.Description, Enabled: true, BrowserVisible: spec.BrowserVisible}
		if err := a.db.CreateTask(t, v); err != nil {
			return nil, err
		}
	} else {
		t.Title, t.Description, t.BrowserVisible = spec.Title, spec.Description, spec.BrowserVisible
		if err := a.db.UpdateTaskInfo(t); err != nil {
			return nil, err
		}
		v.TaskID = id
		if err := a.db.AddVersion(v); err != nil {
			return nil, err
		}
	}
	res.Task = t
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
	a.bus.Publish(TopicTasks, res.Task.ID)
	t, err := a.db.Task(res.Task.ID)
	if err != nil {
		return nil, fmt.Errorf("保存しましたが、保存したタスクを読み直せません: %w", err)
	}
	res.Task = t
	return &res, nil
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
	if _, err := a.db.Task(id); err != nil {
		return "", err
	}
	if author == AuthorAI && !enabled {
		return a.requestApproval(store.ApprovalDisable, id, 0, nil)
	}
	if err := a.db.SetEnabled(id, enabled); err != nil {
		return "", err
	}
	a.bus.Publish(TopicTasks, id)
	return "", nil
}

// DeleteTask はタスクを消す。AI が消すときは承認を待つ。
func (a *App) DeleteTask(author, id string) (approval string, err error) {
	if _, err := a.db.Task(id); err != nil {
		return "", err
	}
	if author == AuthorAI {
		return a.requestApproval(store.ApprovalDelete, id, 0, nil)
	}
	if err := a.deleteTask(id); err != nil {
		return "", err
	}
	a.bus.Publish(TopicTasks, id)
	return "", nil
}

// deleteTask はタスクの実行を中止してからタスクを消す。その間は、タスクの実行を始めない。
// 消すと承認待ちも取り下げるので、チャットのカードに知らせる。
func (a *App) deleteTask(id string) error {
	a.lifecycle.Lock()
	a.deleting[id]++
	a.lifecycle.Unlock()
	defer func() {
		a.lifecycle.Lock()
		if a.deleting[id]--; a.deleting[id] <= 0 {
			delete(a.deleting, id)
		}
		a.lifecycle.Unlock()
	}()
	if err := a.cancelTaskRuns(id); err != nil {
		return err
	}
	if err := a.db.DeleteTask(id); err != nil {
		return err
	}
	a.bus.Publish(TopicChat, nil)
	return nil
}

// TaskProgress はタスクの次の実行と、動いている実行。
type TaskProgress struct {
	NextRun *time.Time  `json:"nextRun,omitempty"`
	Running int         `json:"running"`
	Waiting []time.Time `json:"waiting"` // 待機中の実行が再開する時刻
}

func progress(t *store.Task, triggers []Trigger, open []*store.Run) TaskProgress {
	p := TaskProgress{Waiting: []time.Time{}}
	if t.Enabled && t.ActiveVersion > 0 {
		now := time.Now()
		for _, tr := range triggers {
			if n, ok := tr.Next(now); ok && (p.NextRun == nil || n.Before(*p.NextRun)) {
				p.NextRun = &n
			}
		}
	}
	for _, r := range open {
		switch r.Status {
		case store.RunRunning:
			p.Running++
		case store.RunWaiting:
			if r.WaitUntil != nil {
				p.Waiting = append(p.Waiting, *r.WaitUntil)
			}
		}
	}
	return p
}

// TaskView はタスクの詳細。
type TaskView struct {
	*store.Task
	TaskProgress
	Active   *VersionView `json:"active,omitempty"`
	Pending  *VersionView `json:"pending,omitempty"`
	Approval string       `json:"approval,omitempty"`
	LastRun  *store.Run   `json:"lastRun,omitempty"`
}

// VersionView はバージョンと、その静的チェックの結果。
type VersionView struct {
	*store.Version
	Triggers []Trigger `json:"triggers"`
	// Problem は、保存したトリガーを読めなかったときのエラー。読めないバージョンも見せて、何が読めないかを示し、チャットで直させたり消したりできるようにする。
	Problem string `json:"problem,omitempty"`
}

func versionView(v *store.Version) *VersionView {
	if v == nil {
		return nil
	}
	triggers, err := parseTriggers(v.Triggers)
	if err != nil {
		return &VersionView{Version: v, Triggers: []Trigger{}, Problem: err.Error()}
	}
	return &VersionView{Version: v, Triggers: triggers}
}

// versionView はタスクのバージョンを、トリガーを読んだ形で返す。
func (a *App) versionView(taskID string, version int) (*VersionView, error) {
	v, err := a.db.Version(taskID, version)
	if err != nil {
		return nil, err
	}
	return versionView(v), nil
}

// parseTriggers は andy.db に保存したトリガーを読む。
func parseTriggers(raw json.RawMessage) ([]Trigger, error) {
	triggers := []Trigger{}
	if len(raw) == 0 {
		return triggers, nil
	}
	if err := json.Unmarshal(raw, &triggers); err != nil {
		return nil, fmt.Errorf("保存したトリガーを読めません: %w", err)
	}
	return triggers, nil
}

func (a *App) TaskView(id string) (*TaskView, error) {
	t, err := a.db.Task(id)
	if err != nil {
		return nil, err
	}
	v := &TaskView{Task: t}
	var triggers []Trigger
	if t.ActiveVersion > 0 {
		av, err := a.db.Version(id, t.ActiveVersion)
		if err != nil {
			return nil, err
		}
		v.Active = versionView(av)
		triggers = v.Active.Triggers
	}
	pv, err := a.db.PendingVersion(id)
	if err != nil {
		return nil, err
	}
	v.Pending = versionView(pv)
	if pv != nil {
		if v.Approval, err = a.db.PendingApproval(id, store.ApprovalTask); err != nil {
			return nil, err
		}
	}
	last, err := a.db.Runs(id, 1)
	if err != nil {
		return nil, err
	}
	if len(last) > 0 {
		v.LastRun = last[0]
	}
	open, err := a.db.OpenRuns(id)
	if err != nil {
		return nil, err
	}
	v.TaskProgress = progress(t, triggers, open)
	return v, nil
}

// TaskRow はタスクの一覧の 1 行。
type TaskRow struct {
	*store.Task
	TaskProgress
	Triggers   []Trigger `json:"triggers"`
	Pending    bool      `json:"pending"`              // 承認待ちのバージョンがある
	LastStatus string    `json:"lastStatus,omitempty"` // 最後の実行の状態
	Problem    string    `json:"problem,omitempty"`    // 保存したトリガーを読めなかったときのエラー
}

// TaskRows はタスクの一覧を作った順に返す。
func (a *App) TaskRows() ([]*TaskRow, error) {
	ss, err := a.db.TaskSummaries()
	if err != nil {
		return nil, err
	}
	open, err := a.db.OpenRuns("")
	if err != nil {
		return nil, err
	}
	byTask := map[string][]*store.Run{}
	for _, r := range open {
		byTask[r.TaskID] = append(byTask[r.TaskID], r)
	}
	out := make([]*TaskRow, len(ss))
	for i, s := range ss {
		row := &TaskRow{Task: s.Task, Pending: s.Pending, LastStatus: s.LastStatus, Triggers: []Trigger{}}
		if triggers, err := parseTriggers(s.Triggers); err != nil {
			row.Problem = err.Error() // ほかのタスクは見せ、このタスクも開いて、何が読めないかを見たり消したりできるようにする
		} else {
			row.Triggers = triggers
		}
		row.TaskProgress = progress(s.Task, row.Triggers, byTask[s.ID])
		out[i] = row
	}
	return out, nil
}

// TaskFileFormat はエクスポートしたタスクのファイルの印。
const TaskFileFormat = "agentic-andy-task"

// TaskFile はタスクのファイル。エクスポートしたものは Format を持つ。
type TaskFile struct {
	Format string `json:"format,omitempty"`
	TaskSpec
}

// Export はタスクを JSON にし、タスクのタイトルとともに返す。秘密情報の値は入らない(シナリオは名前で参照するだけ)。
func (a *App) Export(id string) (title string, data []byte, err error) {
	t, err := a.db.Task(id)
	if err != nil {
		return "", nil, err
	}
	if t.ActiveVersion == 0 {
		return "", nil, errors.New("承認済みのバージョンがないタスクはエクスポートできません")
	}
	v, err := a.db.Version(id, t.ActiveVersion)
	if err != nil {
		return "", nil, err
	}
	e := TaskFile{Format: TaskFileFormat, TaskSpec: TaskSpec{Title: t.Title, Description: t.Description, Scenario: v.Scenario, BrowserVisible: t.BrowserVisible}}
	if e.Triggers, err = parseTriggers(v.Triggers); err != nil {
		return "", nil, err
	}
	data, err = json.MarshalIndent(e, "", "  ")
	return t.Title, data, err
}

// Import はエクスポートしたタスクを新しいタスクとして取り込む。承認されるまで動かない。
func (a *App) Import(data []byte) (*SaveResult, error) {
	var e TaskFile
	if err := json.Unmarshal(data, &e); err != nil {
		return nil, fmt.Errorf("タスクのファイルを読めません: %w", err)
	}
	if e.Format != TaskFileFormat {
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
	if t, err := a.db.Task(id); err == nil {
		return t.Title
	}
	return id
}

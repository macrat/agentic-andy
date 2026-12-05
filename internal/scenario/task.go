package scenario

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/robfig/cron/v3"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/op"
)

// NameRe はタスクの名前の形。
var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// CronParser は schedule の cron 式を読む。`CRON_TZ=Asia/Tokyo` を前に付けるとその時間帯で、
// なければ PC の時間帯で数える。
var CronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// Task はシナリオと、それを起動するきっかけの組。登録・承認・実行の単位。
type Task struct {
	// Trigger は自動で起動するきっかけ。nil なら手で起動するときだけ動く。
	Trigger  *Trigger
	Scenario *Scenario
	// Raw はシナリオの JSON。実行には、始めたときのこの写しを使う。
	Raw []byte
}

// Trigger は自動で起動するきっかけ。Schedule と Watch のどちらか 1 つを持つ。
type Trigger struct {
	// Schedule は起動する日時。
	Schedule cron.Schedule
	// Watch は、置かれたり変わったりしたら起動するファイル。
	Watch *Watch
	// Args は起動するときにシナリオに渡す引数。
	Args map[string]any
}

// Watch は見張るフォルダのファイル。
type Watch struct {
	// Folder は見張るフォルダの絶対パス。
	Folder string
	// Pattern は Folder からの glob(区切りは /)。
	Pattern string
	// Param は、作業フォルダに写したファイルのパスを渡す引数。
	Param string
}

// Next は after より後の次の起動日時。日時で起動しないならゼロ値。
func (t *Trigger) Next(after time.Time) time.Time {
	if t.Schedule == nil {
		return time.Time{}
	}
	return t.Schedule.Next(after)
}

// Flows はシナリオのデータの流れ。見張るファイルを渡す引数は、見張るフォルダから来たものとして出す。
func (t *Task) Flows() []Flow {
	var origins map[string]string
	if t.Trigger != nil && t.Trigger.Watch != nil {
		origins = map[string]string{t.Trigger.Watch.Param: "watch:" + t.Trigger.Watch.Folder}
	}
	return Flows(t.Scenario, origins)
}

// LoadTask は JSON をタスクとして読み、決まりを確かめる。誤りの位置はタスクの JSON の中。
func LoadTask(raw []byte, catalog *op.Catalog) (*Task, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, diag.List{{Message: "JSON として読めません: " + err.Error()}}
	}
	p := &parser{catalog: catalog}
	o := p.object(v, "")
	if o == nil {
		return nil, p.errs
	}
	t := &Task{}
	if sv, ok := o.get("scenario", true); ok {
		var err error
		if t.Raw, err = json.Marshal(sv); err != nil {
			return nil, err
		}
		if t.Scenario, err = Load(t.Raw, catalog); err != nil {
			for _, e := range diag.From(err) {
				p.errs = append(p.errs, diag.Error{Path: "/scenario" + e.Path, Message: e.Message})
			}
		}
	}
	if to := o.child("trigger", false); to != nil {
		t.Trigger = p.trigger(to, t.Scenario)
	}
	o.done()
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	return t, nil
}

func (p *parser) trigger(o *object, s *Scenario) *Trigger {
	t := &Trigger{Args: map[string]any{}}
	switch o.oneOf("schedule", "watch") {
	case "schedule":
		if expr := o.str("schedule", true); expr != "" {
			sch, err := CronParser.Parse(expr)
			if err != nil {
				p.errs.Add(o.at("schedule"), "cron 式として読めません: %v", err)
			}
			t.Schedule = sch
		}
	case "watch":
		t.Watch = p.watch(o.child("watch", true), s)
	}
	if ao := o.child("args", false); ao != nil {
		for k := range ao.m {
			ao.used[k] = true
		}
		t.Args = ao.m
	}
	o.done()
	if s == nil {
		return t
	}
	argsPath := o.at("args")
	if t.Watch == nil || t.Watch.Param == "" {
		p.errs = append(p.errs, CheckParams(s, t.Args, argsPath)...)
		return t
	}
	paramPath := diag.Pointer(argsPath, t.Watch.Param)
	if _, ok := t.Args[t.Watch.Param]; ok {
		p.errs.Add(paramPath, "watch.param の引数は見張るファイルのパスを渡すので書けません")
		return t
	}
	// 見張るファイルの引数には、起動するときに作業フォルダに写したファイルのパス(文字列)が入る
	args := maps.Clone(t.Args)
	args[t.Watch.Param] = "file"
	for _, e := range CheckParams(s, args, argsPath) {
		if e.Path == paramPath {
			e = diag.Error{Path: o.at("watch") + "/param", Message: "ファイルのパス(文字列)を受け取れません: " + e.Message}
		}
		p.errs = append(p.errs, e)
	}
	return t
}

func (p *parser) watch(o *object, s *Scenario) *Watch {
	if o == nil {
		return nil
	}
	w := &Watch{Folder: o.str("folder", true), Pattern: o.str("pattern", true), Param: o.name("param", true)}
	if _, ok := o.m["folder"]; ok && !filepath.IsAbs(w.Folder) {
		p.errs.Add(o.at("folder"), "絶対パスではありません")
	}
	if _, ok := o.m["pattern"]; ok && (w.Pattern == "" || !doublestar.ValidatePattern(w.Pattern)) {
		p.errs.Add(o.at("pattern"), "glob として読めません")
	}
	if s != nil && w.Param != "" && s.ParamSchema(w.Param) == nil {
		p.errs.Add(o.at("param"), "シナリオの params にありません")
	}
	o.done()
	return w
}

package scenario

import (
	"encoding/json"
	"regexp"
	"time"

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

// Trigger は自動で起動するきっかけ。
type Trigger struct {
	Schedule cron.Schedule
	// Args は起動するときにシナリオに渡す引数。
	Args map[string]any
}

// Next は after より後の次の起動日時。
func (t *Trigger) Next(after time.Time) time.Time { return t.Schedule.Next(after) }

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
		t.Trigger = &Trigger{}
		if expr := to.str("schedule", true); expr != "" {
			sch, err := CronParser.Parse(expr)
			if err != nil {
				p.errs.Add(to.at("schedule"), "cron 式として読めません: %v", err)
			}
			t.Trigger.Schedule = sch
		}
		args := map[string]any{}
		if ao := to.child("args", false); ao != nil {
			for k := range ao.m {
				ao.used[k] = true
			}
			args = ao.m
		}
		t.Trigger.Args = args
		if t.Scenario != nil {
			p.errs = append(p.errs, CheckParams(t.Scenario, args, to.at("args"))...)
		}
		to.done()
	}
	o.done()
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	return t, nil
}

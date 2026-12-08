package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/store"
)

// Investigation は調査セッションの結果。
type Investigation struct {
	Cause      string `json:"cause" jsonschema:"原因(利用者に分かる言葉で)"`
	Confidence string `json:"confidence"`
	Fix        string `json:"fix" jsonschema:"直し方の提案(シナリオのどこをどう変えるか)"`
}

// investigationRecord は残す調査の結果。Unavailable は調べられなかった理由(LLM の設定や障害)で、利用者が直す。
// At は調べ終えた時刻で、それより後に出した失敗カードがこの失敗のカード。
type investigationRecord struct {
	Investigation
	Unavailable string    `json:"unavailable,omitempty"`
	At          time.Time `json:"at"`
}

var investigationSchema = func() map[string]any {
	s := agent.JSONSchema[Investigation]()
	s.Properties["confidence"].Enum = []any{"高", "中", "低"}
	return agent.ForLLM(s)
}()

// investigate は失敗した実行を調べ、結果を残してから利用者に伝える。
func (a *App) investigate(ctx context.Context, runID string) {
	run, err := a.db.Run(runID)
	if err != nil {
		a.Alert(fmt.Sprintf("実行 %s が失敗しましたが、調べるために読めません", runID), err)
		return
	}
	unknown := Investigation{Cause: run.Error, Confidence: "低"}
	rec := investigationRecord{Investigation: unknown}
	if err := a.investigateWithAI(ctx, run, &rec.Investigation); err != nil {
		if ctx.Err() != nil {
			return
		}
		rec = investigationRecord{Investigation: unknown, Unavailable: err.Error()}
	}
	rec.At = time.Now()
	saved, err := a.db.SetInvestigation(run, rec)
	if err != nil {
		a.Alert(fmt.Sprintf("タスク「%s」の実行 %s が失敗しましたが、調べた結果を保存できません", a.taskTitle(run.TaskID), runID), err)
		return
	}
	if !saved { // 調べている間に再開したので、この失敗はもう知らせない
		return
	}
	run.Investigation = mustJSON(rec)
	a.reportFailure(run, rec)
}

func (a *App) investigateWithAI(ctx context.Context, run *store.Run, res *Investigation) error {
	ag, err := a.agent(ctx, roleInvestigator)
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf("タスク %s の実行 %s が、ステップ %s で失敗しました。\nエラー: %s\nget_run_log と get_task で調べてください。",
		run.TaskID, run.ID, run.ErrorStep, run.Error)
	_, answer, err := ag.RunStructured(ctx, []llm.Message{{Role: "user", Text: prompt}}, investigationSchema)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(answer), res)
}

// reportFailure は調査の結果をコーディネーターに伝える。コーディネーターが直し方を添えて利用者に直すかを
// 聞いたあとに、失敗カードを出す。
func (a *App) reportFailure(run *store.Run, res investigationRecord) {
	title := a.taskTitle(run.TaskID)
	a.coord.enqueue(turn{
		note: fmt.Sprintf("タスク「%s」(%s)の実行 %s がステップ %s で失敗し、失敗カードを出しました。%s",
			title, run.TaskID, run.ID, run.ErrorStep, findings(res)),
		text: fmt.Sprintf("[お知らせ] タスク「%s」(%s)の実行 %s がステップ %s で失敗しました。\n%s\n"+
			"利用者に、何が起きたかと直し方の案を短く伝え、直すかを聞いてください。あなたの答えのすぐあとに、"+
			"「修正」「スキップ」「タスクを無効化」のボタンがある失敗カードが出ます。",
			title, run.TaskID, run.ID, run.ErrorStep, findings(res)),
		after: func() {
			// コーディネーターが答えるまでの間に、利用者が実行の画面で再開や中止を決めていたら出さない。
			// タスクごと消していても出さない。
			if r, err := a.db.Run(run.ID); errors.Is(err, store.ErrNotFound) || err == nil && (r.Status != store.RunFailed || r.Decision != "" || r.EndedAt != nil) {
				return
			}
			if err := a.postCard(fmt.Sprintf("タスク「%s」の実行が失敗しました。", title), store.CardFailure, run.ID); err != nil {
				a.Alert(fmt.Sprintf("タスク「%s」の実行 %s が失敗しましたが、失敗カードを出せません", title, run.ID), err)
			}
			a.bus.Publish(TopicRuns, run.ID)
		},
	})
}

// findings は、コーディネーターに伝える調査の結果。
func findings(res investigationRecord) string {
	if res.Unavailable != "" {
		return "エラー: " + res.Cause + "\n調査セッションは調べられませんでした(理由は失敗カードで利用者に示します)。get_run_log と get_task で調べてから伝えてください。"
	}
	return fmt.Sprintf("調査セッションの結果: 原因は %s(確度 %s)。直し方の案: %s", res.Cause, res.Confidence, res.Fix)
}

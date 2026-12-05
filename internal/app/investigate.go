package app

import (
	"context"
	"encoding/json"
	"fmt"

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

var investigationSchema = func() map[string]any {
	s := agent.JSONSchema[Investigation]()
	s.Properties["confidence"].Enum = []any{"高", "中", "低"}
	return agent.ForLLM(s)
}()

// investigate は失敗した実行を調べ、結果を残してから利用者に伝える。
func (a *App) investigate(ctx context.Context, runID string) {
	run, err := a.db.Run(runID)
	if err != nil {
		return
	}
	res := Investigation{Cause: run.Error, Confidence: "低"}
	if ag, err := a.agent(ctx, roleInvestigator); err != nil {
		res.Fix = "調査できませんでした: " + err.Error()
	} else {
		prompt := fmt.Sprintf("タスク %s の実行 %s が、手順 %s で失敗しました。\n誤り: %s\nget_run_log と get_task で調べてください。",
			run.TaskID, run.ID, run.ErrorStep, run.Error)
		_, answer, err := ag.RunStructured(ctx, []llm.Message{{Role: "user", Text: prompt}}, investigationSchema)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = json.Unmarshal([]byte(answer), &res)
		}
		if err != nil {
			res = Investigation{Cause: run.Error, Confidence: "低", Fix: "調査できませんでした: " + err.Error()}
		}
	}
	if err := a.db.SetInvestigation(runID, res); err != nil {
		a.log.Error("調査の結果を保存できません", "run", runID, "err", err)
		return
	}
	run.Investigation = mustJSON(res)
	a.reportFailure(run)
}

// reportFailure は調査の結果をコーディネーターに伝える。コーディネーターが直し方を添えて利用者に直すかを
// 聞いたあとに、失敗カードを出す。
func (a *App) reportFailure(run *store.Run) {
	var res Investigation
	_ = json.Unmarshal(run.Investigation, &res)
	title := a.taskTitle(run.TaskID)
	a.coord.enqueue(turn{
		text: fmt.Sprintf("[お知らせ] タスク「%s」(%s)の実行 %s が手順 %s で失敗し、調査セッションが調べました。\n"+
			"原因: %s(確度 %s)\n直し方の案: %s\n"+
			"利用者に、何が起きたかと直し方の案を短く伝え、直すかを聞いてください。あなたの答えのすぐあとに、"+
			"「修正」「スキップ」「タスクを無効化」のボタンがある失敗カードが出ます。",
			title, run.TaskID, run.ID, run.ErrorStep, res.Cause, res.Confidence, res.Fix),
		after: func() {
			if err := a.postCard(fmt.Sprintf("タスク「%s」の実行が失敗しました。", title), store.CardFailure, run.ID); err != nil {
				a.log.Error("失敗カードを出せません", "run", run.ID, "err", err)
			}
			a.bus.Publish(TopicRuns, run.ID)
		},
	})
}

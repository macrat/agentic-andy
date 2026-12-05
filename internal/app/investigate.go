package app

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/llm"
)

// Investigation は調査セッションの結果。
type Investigation struct {
	Cause      string `json:"cause" jsonschema:"原因(利用者に分かる言葉で)"`
	Confidence string `json:"confidence"`
	Fix        string `json:"fix" jsonschema:"直し方の提案(シナリオのどこをどう変えるか)"`
}

var investigationSchema = func() map[string]any {
	s := agent.SchemaFor[Investigation]()
	s["properties"].(map[string]any)["confidence"].(map[string]any)["enum"] = []any{"高", "中", "低"}
	return s
}()

// investigate は失敗した実行を調べ、結果をコーディネーターに伝える。コーディネーターが直し方を添えて
// 利用者に直すかを聞いたあとに、失敗カードを出す。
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
	title := a.taskTitle(run.TaskID)
	a.coord.enqueue(turn{
		text: fmt.Sprintf("[お知らせ] タスク「%s」(%s)の実行 %s が手順 %s で失敗し、調査セッションが調べました。\n"+
			"原因: %s(確度 %s)\n直し方の案: %s\n"+
			"利用者に、何が起きたかと直し方の案を短く伝え、直すかを聞いてください。あなたの答えのすぐあとに、"+
			"「修正」「スキップ」「タスクを無効化」のボタンがある失敗カードが出ます。",
			title, run.TaskID, runID, run.ErrorStep, res.Cause, res.Confidence, res.Fix),
		// 調査の結果は失敗カードと一緒に残す。カードを出す前に終了したら、次の起動で調べ直す。
		after: func() {
			if err := a.db.SetInvestigation(runID, res); err != nil {
				a.log.Error("調査の結果を保存できません", "run", runID, "err", err)
			}
			if err := a.postCard(fmt.Sprintf("タスク「%s」の実行が失敗しました。", title), "failure", runID); err != nil {
				a.log.Error("失敗カードを出せません", "run", runID, "err", err)
			}
			a.bus.Publish(TopicRuns, runID)
		},
	})
}

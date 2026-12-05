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
	Cause      string `json:"cause"`
	Confidence string `json:"confidence"`
	Fix        string `json:"fix"`
}

var investigationSchema = agent.Schema(map[string]any{
	"cause":      map[string]any{"type": "string", "description": "原因(利用者に分かる言葉で)"},
	"confidence": map[string]any{"type": "string", "enum": []any{"高", "中", "低"}},
	"fix":        map[string]any{"type": "string", "description": "直し方の提案(シナリオのどこをどう変えるか)"},
}, "cause", "confidence", "fix")

// investigate は失敗した実行を調べ、結果を添えて失敗カードを出す。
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
	}
	title := a.taskTitle(run.TaskID)
	if err := a.postCard(fmt.Sprintf("タスク「%s」の実行が失敗しました。", title), "failure", runID); err != nil {
		a.log.Error("失敗カードを出せません", "run", runID, "err", err)
	}
	a.coord.note(fmt.Sprintf("タスク「%s」(%s)の実行 %s が手順 %s で失敗し、失敗カードを出しました。原因: %s(確度 %s)。提案: %s",
		title, run.TaskID, runID, run.ErrorStep, res.Cause, res.Confidence, res.Fix))
	a.bus.Publish(TopicRuns, runID)
}

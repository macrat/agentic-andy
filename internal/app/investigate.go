package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/macrat/agentic-andy/internal/llm"
)

// Investigation は調査セッションの結果。
type Investigation struct {
	Cause      string `json:"cause"`
	Confidence string `json:"confidence"`
	Fix        string `json:"fix"`
}

// investigate は失敗した実行を調べ、結果を添えて失敗カードを出す。
func (a *App) investigate(ctx context.Context, runID string) {
	run, err := a.DB.Run(runID)
	if err != nil {
		return
	}
	res := Investigation{Cause: run.Error, Confidence: "低"}
	if ag, err := a.agent(ctx, roleInvestigator); err != nil {
		res.Fix = "調査できませんでした: " + err.Error()
	} else {
		prompt := fmt.Sprintf("タスク %s の実行 %s が、手順 %s で失敗しました。\n誤り: %s\nget_run_log と get_task で調べてください。",
			run.TaskID, run.ID, run.ErrorStep, run.Error)
		_, answer, err := ag.Run(ctx, []llm.Message{{Role: "user", Text: prompt}})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			res.Fix = "調査できませんでした: " + err.Error()
		} else if err := json.Unmarshal([]byte(jsonPart(answer)), &res); err != nil || res.Cause == "" {
			res = Investigation{Cause: strings.TrimSpace(answer), Confidence: "低"}
		}
	}
	if err := a.DB.SetInvestigation(runID, res); err != nil {
		a.log.Error("調査の結果を保存できません", "run", runID, "err", err)
	}
	title := run.TaskID
	if t, err := a.DB.Task(run.TaskID); err == nil {
		title = t.Title
	}
	if err := a.postCard(fmt.Sprintf("タスク「%s」の実行が失敗しました。", title), "failure", runID); err != nil {
		a.log.Error("失敗カードを出せません", "run", runID, "err", err)
	}
	a.coord.note(fmt.Sprintf("タスク「%s」(%s)の実行 %s が手順 %s で失敗し、失敗カードを出しました。原因: %s(確度 %s)。提案: %s",
		title, run.TaskID, runID, run.ErrorStep, res.Cause, res.Confidence, res.Fix))
	a.Bus.Publish(TopicRuns, runID)
}

// jsonPart は答えの中の JSON のオブジェクトを取り出す(コードブロックで囲まれていても読めるように)。
func jsonPart(s string) string {
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j < i {
		return s
	}
	return s[i : j+1]
}

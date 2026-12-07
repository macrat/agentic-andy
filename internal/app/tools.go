package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/opdoc"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/macrat/agentic-andy/internal/text"
)

// ツールの引数。コーディネーターのツールと MCP サーバーで共通のものは公開する。
type (
	TaskIDArgs struct {
		ID string `json:"id" jsonschema:"タスクの ID"`
	}
	RunIDArgs struct {
		RunID string `json:"run_id" jsonschema:"実行の ID"`
	}
	UpdateTaskArgs struct {
		ID string `json:"id" jsonschema:"変えるタスクの ID"`
		TaskSpec
	}
	EnabledArgs struct {
		ID      string `json:"id" jsonschema:"タスクの ID"`
		Enabled bool   `json:"enabled"`
	}
)

type (
	noArgs       struct{}
	listRunsArgs struct {
		TaskID string `json:"task_id,omitempty" jsonschema:"このタスクの実行だけを返す"`
		Limit  int    `json:"limit,omitempty" jsonschema:"返す数(既定 20、最大 100)"`
	}
	oneShotArgs struct {
		Scenario json.RawMessage `json:"scenario" jsonschema:"シナリオ"`
		Purpose  string          `json:"purpose" jsonschema:"実行する目的(承認カードに出る)"`
	}
	secretRequestArgs struct {
		Origin string `json:"origin" jsonschema:"秘密情報を使うオリジン(例: https://example.com)"`
		Name   string `json:"name" jsonschema:"秘密情報の名前"`
		Reason string `json:"reason" jsonschema:"利用者に示す、入力を頼む理由"`
	}
)

// errRefused は、調査セッションがタスクや実行を変えようとしたか、利用者に何かを頼もうとしたときのエラー。
var errRefused = errors.New("調査セッションでは、タスクと実行の変更、利用者への依頼(承認・秘密情報の入力)はできません")

// tools はコーディネーターと調査セッションのツール。調査セッションは同じツールを持つが、調べるだけなので errRefused の操作は断る。
func (a *App) tools(r role) []*agent.Tool {
	investigating := r == roleInvestigator
	// scenarioTool はシナリオを受け取るツールに、シナリオの書き方を添える。
	scenarioTool := func(t *agent.Tool) *agent.Tool {
		t.Guide = scenario.Guide
		return t
	}
	return append(opdoc.Tools(a.ops, nil),
		agent.NewTool("list_tasks", "タスクの一覧。タスクの ID・タイトル・有効か・次の実行・最後の結果・承認待ちかを返す。",
			func(ctx context.Context, _ noArgs) (string, error) {
				rows, err := a.TaskRows()
				return agent.JSON(rows), err
			}),
		agent.NewTool("get_task", "タスクの詳細。id のタスクの、有効なバージョンと承認待ちのバージョン(シナリオ・起動のきっかけ・読むもの送るもの)を返す。",
			func(ctx context.Context, in TaskIDArgs) (string, error) {
				v, err := a.TaskView(in.ID)
				return agent.JSON(v), err
			}),
		scenarioTool(agent.NewTool("add_task", "タスクを登録する。シナリオにエラーがあればエラーを返す。利用者が承認するまで動かない。",
			func(ctx context.Context, in TaskSpec) (string, error) {
				if investigating {
					return "", errRefused
				}
				res, err := a.SaveTask(AuthorAI, "", in)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("タスク %s を登録しました。承認カードを出したので、利用者が承認すると動きます。", res.Task.ID), nil
			})),
		scenarioTool(agent.NewTool("update_task", "タスクを変える。id のタスクを、渡した内容に置き換える(項目はすべて渡す)。シナリオにエラーがあればエラーを返す。読むもの・送り先と送るデータの組み合わせが変わるときは、利用者の承認を待つ。",
			func(ctx context.Context, in UpdateTaskArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				res, err := a.UpdateTask(AuthorAI, in)
				if err != nil {
					return "", err
				}
				if res.Approval != "" {
					return "変更しました。読むもの・送るものが変わったので、利用者の承認を待っています。", nil
				}
				return "変更しました。新しいバージョンが有効になりました。", nil
			})),
		agent.NewTool("delete_task", "タスクを削除する。利用者の承認を待つ。",
			func(ctx context.Context, in TaskIDArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				if _, err := a.DeleteTask(AuthorAI, in.ID); err != nil {
					return "", err
				}
				return "削除の確認カードを出しました。", nil
			}),
		agent.NewTool("set_task_enabled", "タスクを有効(enabled: true)か無効にする。無効にするときは利用者の承認を待つ。",
			func(ctx context.Context, in EnabledArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				ap, err := a.SetEnabled(AuthorAI, in.ID, in.Enabled)
				if err != nil {
					return "", err
				}
				if ap != "" {
					return "無効にする確認カードを出しました。", nil
				}
				return "有効にしました。", nil
			}),
		agent.NewTool("list_runs", "実行の記録の一覧。新しい順に返す。task_id を渡すとそのタスクだけ。",
			func(ctx context.Context, in listRunsArgs) (string, error) {
				if in.Limit <= 0 {
					in.Limit = 20
				} else if in.Limit > 100 {
					in.Limit = 100
				}
				runs, err := a.db.Runs(in.TaskID, in.Limit)
				return agent.JSON(runs), err
			}),
		agent.NewTool("get_run_log", "実行のログ。run_id の実行の状態・エラー・ステップごとの記録を返す。",
			func(ctx context.Context, in RunIDArgs) (string, error) {
				v, err := a.RunView(in.RunID)
				return agent.JSON(v), err
			}),
		scenarioTool(agent.NewTool("run_scenario",
			"タスクにしないシナリオを 1 回実行する。purpose に目的を書く。外とつながる・データを変える操作があれば承認カードを出し、承認されると実行する。"+
				"結果は終わったら [お知らせ] で届く(調査では、承認の要らないものだけを実行し、終わるまで待って結果を返す)。",
			func(ctx context.Context, in oneShotArgs) (string, error) {
				if investigating {
					return a.tryOneShot(ctx, in.Scenario, in.Purpose)
				}
				return a.requestOneShot(in.Scenario, in.Purpose)
			})),
		agent.NewTool("cancel_run", "run_id の実行を中止する。",
			func(ctx context.Context, in RunIDArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				return "中止しました。", a.Cancel(in.RunID)
			}),
		agent.NewTool("resume_run", "run_id の止まった実行を、止まった位置から、タスクのいま有効なバージョンで再開する。",
			func(ctx context.Context, in RunIDArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				return "再開しました。", a.Resume(in.RunID)
			}),
		agent.NewTool("list_models", "llm.chat の model に書ける \"接続先の名前/モデル名\" の一覧を返す。",
			func(ctx context.Context, in ModelsArgs) (string, error) {
				list, err := a.Models(ctx, in.Query)
				if err != nil && len(list) > 0 {
					// 読めた接続先のものは使えるので、読めなかったことと一緒に返す。
					return agent.JSON(list) + "\nエラー: " + err.Error(), nil
				}
				return agent.JSON(list), err
			}),
		agent.NewTool("list_secrets", "保存されている秘密情報のオリジンと名前の一覧を返す。値は返さない。",
			func(ctx context.Context, _ noArgs) (string, error) {
				list, err := a.Secrets()
				return agent.JSON(list), err
			}),
		agent.NewTool("request_secret", "利用者に秘密情報の入力を頼む。origin で使う秘密情報 name の入力カードを出す。値はあなたには見えない。シナリオでは browser.type の secret か、mcp の URL のサーバーの secret(origin はその URL のオリジン。Authorization: Bearer で送る)で使う。",
			func(ctx context.Context, in secretRequestArgs) (string, error) {
				if investigating {
					return "", errRefused
				}
				if err := a.RequestSecret(in.Origin, in.Name, in.Reason); err != nil {
					return "", err
				}
				return "入力カードを出しました。入力されると [お知らせ] で届きます。", nil
			}),
	)
}

// requestOneShot は単発実行を始めるか、外とつながるものなら承認カードを出す。結果はコーディネーターに届く。
func (a *App) requestOneShot(raw json.RawMessage, purpose string) (string, error) {
	rep, eps, need, err := a.oneShotNeeds(raw)
	if err != nil {
		return "", err
	}
	if len(need) == 0 {
		run, err := a.startOneShot(raw, purpose)
		if err != nil {
			return "", err
		}
		return "実行 " + run.ID + " を始めました。結果は終わったら [お知らせ] で届きます。", nil
	}
	if _, err := a.requestApproval(store.ApprovalOneShot, "", 0, oneShotPayload{Scenario: raw, Report: mustJSON(rep), Purpose: purpose, Endpoints: eps}); err != nil {
		return "", err
	}
	return "承認カードを出しました(承認が要る相手: " + strings.Join(need, ", ") + ")。承認されると実行し、結果は [お知らせ] で届きます。", nil
}

// tryOneShot は、調査セッションが確かめるための単発実行。承認の要るものは断り、終わるまで待って結果を返す。
func (a *App) tryOneShot(ctx context.Context, raw json.RawMessage, purpose string) (string, error) {
	rep, _, need, err := a.oneShotNeeds(raw)
	if err != nil {
		return "", err
	}
	if len(need) > 0 {
		return "", fmt.Errorf("%w(承認が要る相手: %s)", errRefused, strings.Join(need, ", "))
	}
	if rep.Chat {
		return "", fmt.Errorf("%w(チャットへの送信)", errRefused)
	}
	run, err := a.runAndWait(ctx, raw, RunTrigger{Type: TriggerProbe, Purpose: purpose})
	if err != nil {
		return "", err
	}
	if run.Status == store.RunSucceeded {
		return fmt.Sprintf("実行 %s が終わりました。出力: %s", run.ID, text.Truncate(string(run.Output), 20000)), nil
	}
	return fmt.Sprintf("実行 %s はステップ %s で止まりました(%s): %s", run.ID, run.ErrorStep, run.Status, run.Error), nil
}

// oneShotNeeds は単発実行のシナリオを確かめ、外とつながる相手(eps)と、そのうち承認の要る相手(need)を返す。
func (a *App) oneShotNeeds(raw json.RawMessage) (rep *scenario.Report, eps, need []string, err error) {
	_, rep = a.Check(raw, nil)
	if !rep.OK() {
		return nil, nil, nil, &ProblemsError{rep}
	}
	always, err := a.db.AlwaysApproved()
	if err != nil {
		return nil, nil, nil, err
	}
	eps = endpoints(rep)
	for _, e := range eps {
		if !slices.Contains(always, e) {
			need = append(need, e)
		}
	}
	return rep, eps, need, nil
}

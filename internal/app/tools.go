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
	"github.com/macrat/agentic-andy/internal/store"
)

var (
	strProp   = map[string]any{"type": "string"}
	boolProp  = map[string]any{"type": "boolean"}
	objProp   = map[string]any{"type": "object"}
	taskProps = map[string]any{
		"title": strProp, "description": strProp, "scenario": objProp,
		"triggers": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"type":   map[string]any{"type": "string", "enum": []any{TriggerSchedule, TriggerFolder}},
			"cron":   map[string]any{"type": "string", "description": "schedule の時刻(分 時 日 月 曜日、ローカル時刻)"},
			"folder": map[string]any{"type": "string", "description": "folder の監視するフォルダの絶対パス"}}}},
		"browser_visible": map[string]any{"type": "boolean", "description": "ブラウザの画面を出すか(既定は出さない)"},
	}
)

type taskArgs struct {
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	Description    string          `json:"description"`
	Scenario       json.RawMessage `json:"scenario"`
	Triggers       []Trigger       `json:"triggers"`
	BrowserVisible bool            `json:"browser_visible"`
}

func (t taskArgs) spec() TaskSpec {
	return TaskSpec{Title: t.Title, Description: t.Description, Scenario: t.Scenario, Triggers: t.Triggers, BrowserVisible: t.BrowserVisible}
}

func withID(props map[string]any) map[string]any {
	p := map[string]any{"id": strProp}
	for k, v := range props {
		p[k] = v
	}
	return p
}

// errRefused は、調査セッションが承認の要る操作やタスクの変更を求めたときの誤り。
var errRefused = errors.New("調査セッションでは、タスクの変更と承認が要る操作はできません")

// tools はコーディネーターと調査セッションのツール。調査セッションは同じツールを持つが、変更と承認の要る操作は断る。
func (a *App) tools(r role) []*agent.Tool {
	inv := r == roleInvestigator
	refuse := func(fn func(context.Context, json.RawMessage) (string, error)) func(context.Context, json.RawMessage) (string, error) {
		if inv {
			return func(context.Context, json.RawMessage) (string, error) { return "", errRefused }
		}
		return fn
	}
	return []*agent.Tool{
		{Name: "list_tasks", Summary: "タスクの一覧", Description: "タスクの ID・タイトル・有効か・次の実行・最後の結果・承認待ちかを返す。",
			Schema: agent.Schema(map[string]any{}),
			Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
				vs, err := a.TaskViews()
				if err != nil {
					return "", err
				}
				type row struct {
					ID, Title, LastStatus string
					Enabled, Pending      bool
					NextRun               any
				}
				out := []row{}
				for _, v := range vs {
					rw := row{ID: v.ID, Title: v.Title, Enabled: v.Enabled, Pending: v.Pending != nil, NextRun: v.NextRun}
					if v.LastRun != nil {
						rw.LastStatus = v.LastRun.Status
					}
					out = append(out, rw)
				}
				return agent.JSON(out), nil
			}},
		{Name: "get_task", Summary: "タスクの詳細(シナリオ・起動のきっかけ・読むもの送るもの)", Description: "id のタスクの、有効なバージョンと承認待ちのバージョンを返す。",
			Schema: agent.Schema(map[string]any{"id": strProp}, "id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ ID string }](raw)
				if err != nil {
					return "", err
				}
				v, err := a.TaskView(args.ID)
				return agent.JSON(v), err
			}},
		{Name: "check_scenario", Summary: "シナリオの静的チェック(誤り・読むもの・送るもの)", Description: "scenario と triggers を確かめ、誤りと、読むもの・送り先と送るデータを返す。",
			Schema: agent.Schema(map[string]any{"scenario": objProp, "triggers": taskProps["triggers"]}, "scenario"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[taskArgs](raw)
				if err != nil {
					return "", err
				}
				_, rep := a.Check(args.Scenario, args.Triggers)
				return agent.JSON(rep), nil
			}},
		{Name: "add_task", Summary: "タスクを登録する(利用者の承認を待つ)", Description: "タスクを登録する。利用者が承認するまで動かない。",
			Schema: agent.Schema(taskProps, "title", "description", "scenario", "triggers"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[taskArgs](raw)
				if err != nil {
					return "", err
				}
				res, err := a.SaveTask(AuthorAI, "", args.spec())
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("タスク %s を登録しました。承認カードを出したので、利用者が承認すると動きます。", res.Task.ID), nil
			})},
		{Name: "update_task", Summary: "タスクを変える", Description: "id のタスクを、渡した内容に置き換える(項目はすべて渡す)。読むもの・送り先と送るデータの組み合わせが変わるときは、利用者の承認を待つ。",
			Schema: agent.Schema(withID(taskProps), "id", "title", "description", "scenario", "triggers"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[taskArgs](raw)
				if err != nil {
					return "", err
				}
				res, err := a.SaveTask(AuthorAI, args.ID, args.spec())
				if err != nil {
					return "", err
				}
				if res.Approval != "" {
					return "変更しました。読むもの・送るものが変わったので、利用者の承認を待っています。", nil
				}
				return "変更しました。新しいバージョンが有効になりました。", nil
			})},
		{Name: "delete_task", Summary: "タスクを削除する(利用者の承認を待つ)", Description: "id のタスクを削除する。利用者の承認を待つ。",
			Schema: agent.Schema(map[string]any{"id": strProp}, "id"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ ID string }](raw)
				if err != nil {
					return "", err
				}
				if _, err := a.DeleteTask(AuthorAI, args.ID); err != nil {
					return "", err
				}
				return "削除の確認カードを出しました。", nil
			})},
		{Name: "set_task_enabled", Summary: "タスクを有効・無効にする(無効にするときは利用者の承認を待つ)", Description: "id のタスクを有効(enabled: true)か無効にする。",
			Schema: agent.Schema(map[string]any{"id": strProp, "enabled": boolProp}, "id", "enabled"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					ID      string
					Enabled bool
				}](raw)
				if err != nil {
					return "", err
				}
				if inv {
					return "", errRefused
				}
				ap, err := a.SetEnabled(AuthorAI, args.ID, args.Enabled)
				if err != nil {
					return "", err
				}
				if ap != "" {
					return "無効にする確認カードを出しました。", nil
				}
				return "有効にしました。", nil
			}},
		{Name: "run_task", Summary: "タスクを今すぐ 1 回実行する", Description: "id のタスクの有効なバージョンを、今すぐ実行する。承認待ちのバージョンは動かない。",
			Schema: agent.Schema(map[string]any{"id": strProp}, "id"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ ID string }](raw)
				if err != nil {
					return "", err
				}
				run, err := a.StartTask(args.ID, map[string]any{"type": "manual"}, "")
				if err != nil {
					return "", err
				}
				return "実行 " + run.ID + " を始めました。", nil
			})},
		{Name: "list_runs", Summary: "実行の記録の一覧", Description: "新しい順に実行の記録を返す。task_id を渡すとそのタスクだけ。",
			Schema: agent.Schema(map[string]any{"task_id": strProp, "limit": map[string]any{"type": "integer"}}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					TaskID string `json:"task_id"`
					Limit  int
				}](raw)
				if err != nil {
					return "", err
				}
				if args.Limit <= 0 || args.Limit > 100 {
					args.Limit = 20
				}
				runs, err := a.DB.Runs(args.TaskID, args.Limit)
				for _, r := range runs {
					r.Scenario = nil
				}
				return agent.JSON(runs), err
			}},
		{Name: "get_run_log", Summary: "実行のログ(手順ごとの記録)", Description: "run_id の実行の状態・誤り・手順ごとの記録を返す。",
			Schema: agent.Schema(map[string]any{"run_id": strProp}, "run_id"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					RunID string `json:"run_id"`
				}](raw)
				if err != nil {
					return "", err
				}
				v, err := a.RunView(args.RunID)
				return agent.JSON(v), err
			}},
		{Name: "run_scenario", Summary: "単発のシナリオを実行する(外とつながるときは利用者の承認を待つ)",
			Description: "タスクにしないシナリオを 1 回実行する。purpose に目的を書く。外とつながる・データを変える操作があれば承認カードを出し、承認されると実行する。結果は終わったら [お知らせ] で届く。",
			Schema:      agent.Schema(map[string]any{"scenario": objProp, "purpose": strProp}, "scenario", "purpose"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					Scenario json.RawMessage
					Purpose  string
				}](raw)
				if err != nil {
					return "", err
				}
				return a.requestOneShot(args.Scenario, args.Purpose, inv)
			}},
		{Name: "cancel_run", Summary: "実行を中止する", Description: "run_id の実行を中止する。",
			Schema: agent.Schema(map[string]any{"run_id": strProp}, "run_id"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					RunID string `json:"run_id"`
				}](raw)
				if err != nil {
					return "", err
				}
				return "中止しました。", a.Cancel(args.RunID)
			})},
		{Name: "resume_run", Summary: "止まった実行を、止まった位置から再開する", Description: "run_id の止まった実行を、タスクのいま有効なバージョンで再開する。",
			Schema: agent.Schema(map[string]any{"run_id": strProp}, "run_id"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					RunID string `json:"run_id"`
				}](raw)
				if err != nil {
					return "", err
				}
				return "再開しました。", a.Resume(args.RunID)
			})},
		{Name: "request_secret", Summary: "利用者に秘密情報の入力を頼む", Description: "origin(例: https://example.com)で使う秘密情報 name の入力カードを出す。値はあなたには見えない。シナリオでは browser.type の secret で使う。",
			Schema: agent.Schema(map[string]any{"origin": strProp, "name": strProp, "reason": strProp}, "origin", "name", "reason"),
			Run: refuse(func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[store.SecretRequest](raw)
				if err != nil {
					return "", err
				}
				if err := a.RequestSecret(args.Origin, args.Name, args.Reason); err != nil {
					return "", err
				}
				return "入力カードを出しました。入力されると [お知らせ] で届きます。", nil
			})},
		{Name: "list_secrets", Summary: "保存されている秘密情報の名前(オリジンと名前だけ)", Description: "秘密情報のオリジンと名前の一覧を返す。値は返さない。",
			Schema: agent.Schema(map[string]any{}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				s, err := a.DB.Secrets()
				return agent.JSON(s), err
			}},
		{Name: "search_operations", Summary: "シナリオで使える操作を探す", Description: "語を含む操作の名前と説明の一覧を返す。query が空ならすべて。MCP サーバーのツールは、mcp.tools 操作を使う単発のシナリオで調べる。",
			Schema: agent.Schema(map[string]any{"query": strProp}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ Query string }](raw)
				if err != nil {
					return "", err
				}
				return agent.JSON(opdoc.Search(a.Ops, args.Query)), nil
			}},
		{Name: "read_operation", Summary: "操作の定義(引数と結果の型)を読む", Description: "操作の名前を渡すと、引数と結果の型を返す。",
			Schema: agent.Schema(map[string]any{"name": strProp}, "name"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ Name string }](raw)
				if err != nil {
					return "", err
				}
				op, ok := a.Ops[args.Name]
				if !ok {
					return "", fmt.Errorf("操作 %s はありません", args.Name)
				}
				return agent.JSON(opdoc.Define(op)), nil
			}},
	}
}

// requestOneShot は単発実行を始めるか、外とつながるものなら承認カードを出す。調査セッションは承認の要るものを断る。
func (a *App) requestOneShot(raw json.RawMessage, purpose string, investigator bool) (string, error) {
	_, rep := a.Check(raw, nil)
	if !rep.OK() {
		return "", &ProblemsError{rep}
	}
	always, err := a.DB.AlwaysApproved()
	if err != nil {
		return "", err
	}
	var need []string
	for _, e := range endpoints(rep) {
		if !slices.Contains(always, e) {
			need = append(need, e)
		}
	}
	if len(need) == 0 {
		run, err := a.startOneShot(raw, purpose)
		if err != nil {
			return "", err
		}
		return "実行 " + run.ID + " を始めました。結果は終わったら [お知らせ] で届きます。", nil
	}
	if investigator {
		return "", fmt.Errorf("%w(承認が要る相手: %s)", errRefused, strings.Join(need, ", "))
	}
	if _, err := a.requestApproval(store.ApprovalOneShot, "", 0, oneShotPayload{Scenario: raw, Report: rep, Purpose: purpose}); err != nil {
		return "", err
	}
	return "承認カードを出しました(承認が要る相手: " + strings.Join(need, ", ") + ")。承認されると実行し、結果は [お知らせ] で届きます。", nil
}

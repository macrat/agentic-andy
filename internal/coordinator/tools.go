package coordinator

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/origin"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

var (
	str      = map[string]any{"type": "string"}
	taskName = map[string]any{"type": "string", "pattern": scenario.NameRe.String(), "description": "タスクの名前(小文字・数字・ハイフン)"}
	byName   = llm.Object([]any{"name"}, map[string]any{"name": taskName})
	byID     = llm.Object([]any{"id"}, map[string]any{"id": str})
	nothing  = llm.Object([]any{}, map[string]any{})
)

type (
	nameInput struct{ Name string }
	idInput   struct{ ID string }
)

// tools はコーディネーターの LLM に渡すツール。タスクの承認と秘密情報の値には触れさせない。
func (t *turnState) tools() []llm.Tool {
	s := t.svc
	return []llm.Tool{
		llm.NewTool("list_tasks", "登録済みと承認待ちのタスクの一覧(有効か、起動のきっかけ、次回、前回の実行)", nothing,
			func(ctx context.Context, _ struct{}) (any, error) { return s.Tasks(ctx) }),
		llm.NewTool("read_task", "タスクの承認済みの版と承認待ちの下書き(JSON とデータの流れ)", byName,
			func(ctx context.Context, in nameInput) (any, error) { return s.Task(ctx, in.Name) }),
		llm.NewTool("put_task",
			"タスクを検証し、承認待ちの下書きとして置く。同じ名前の下書きは置き換える。登録済みのタスクと同じ名前なら、その変更の下書きになる。"+
				"誤りがあればその位置(task の中の JSON Pointer)と理由を返すので、直してまた呼ぶ。"+
				"通れば利用者に承認のカードを見せ、データの流れ(flows: どのステップが、どこから来たデータを、どこへ渡すか)を返す",
			llm.Object([]any{"name", "task"}, map[string]any{
				"name": taskName,
				"task": map[string]any{"type": "object", "description": "タスクの JSON。形はシステムプロンプトの JSON Schema のとおり"},
			}),
			func(ctx context.Context, in struct {
				Name string
				Task json.RawMessage
			}) (any, error) {
				rev, err := s.PutDraft(ctx, in.Name, in.Task)
				if diag.Is(err) {
					return nil, fmt.Errorf("下書きに誤りがあります。直してまた put_task を呼んでください:\n%w", err)
				}
				if err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindTask, ID: in.Name})
				return map[string]any{"version": rev.Version, "flows": rev.Flows}, nil
			}),
		llm.NewTool("probe_task",
			"タスクの JSON を、下書きにせず利用者にも見せずに、試しと同じ決まりで動かし(読むための印のない送信や保存はしない)、"+
				"終わったときに開いていたページの URL と、セレクタを考えるために整えた HTML(pages)と、出力かエラーを返す。"+
				"サイトの作りを調べてセレクタを決めるのに使う。まず browser.open だけのシナリオでページを見て、"+
				"ログインや検索やページ移動は navigate: true の browser.click で進め、見たいページまで少しずつ足して調べる。"+
				"ログインに要る秘密情報は、先に request_secret で利用者に入れてもらう",
			llm.Object([]any{"name", "task"}, map[string]any{
				"name":   taskName,
				"task":   map[string]any{"type": "object", "description": "タスクの JSON。形はシステムプロンプトの JSON Schema のとおり"},
				"params": map[string]any{"type": "object", "description": "シナリオの引数。省くと起動のきっかけの引数"},
			}),
			func(ctx context.Context, in struct {
				Name   string
				Task   json.RawMessage
				Params map[string]any
			}) (any, error) {
				res, err := s.Probe(ctx, in.Name, in.Task, in.Params)
				if diag.Is(err) {
					return nil, fmt.Errorf("タスクに誤りがあります。直してまた呼んでください:\n%w", err)
				}
				return res, err
			}),
		llm.NewTool("delete_draft", "タスクの承認待ちの下書きを消す。登録済みの版はそのまま残る", byName,
			func(ctx context.Context, in nameInput) (any, error) {
				return "消しました", s.DeleteDraft(ctx, in.Name)
			}),
		llm.NewTool("confirm_delete_task",
			"登録済みのタスク(と承認待ちの下書き)を消すかの確認を、この答えに添えて利用者に見せる。利用者が消すよう頼んだときだけ使う。"+
				"消すのは利用者がカードで確かめてからで、あなたは消せない。消すと自動の起動も止まる。動いている実行と実行の記録は残る",
			byName,
			func(ctx context.Context, in nameInput) (any, error) {
				if _, err := s.Task(ctx, in.Name); err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindDeletion, ID: in.Name})
				return "確認を添えました", nil
			}),
		llm.NewTool("give_file_to_task",
			"利用者がチャットに添えたファイル(テンプレートや名簿など)を、タスクのアーティファクトとして置く。シナリオは artifact.load で作業フォルダに読み出して使う。"+
				"同じ名前は、いちばん新しく添えたものを置く。タスクを承認する前に置いてもよい",
			llm.Object([]any{"file", "task"}, map[string]any{
				"file": map[string]any{"type": "string", "description": "添えたファイルの名前"},
				"task": taskName,
				"name": map[string]any{"type": "string", "description": "アーティファクトの名前。省くとファイルの名前"},
			}),
			func(ctx context.Context, in struct{ File, Task, Name string }) (any, error) {
				content, err := t.file(ctx, in.File)
				if err != nil {
					return nil, err
				}
				return s.PutArtifact(ctx, in.Task, cmp.Or(in.Name, in.File), bytes.NewReader(content))
			}),
		llm.NewTool("start_task", "承認済みのタスクを今すぐ動かす。利用者が動かすよう頼んだときだけ使う。実行のカードを利用者に見せ、実行 ID を返す",
			llm.Object([]any{"name"}, map[string]any{
				"name":   taskName,
				"params": map[string]any{"type": "object", "description": "シナリオの引数"},
			}),
			func(ctx context.Context, in struct {
				Name   string
				Params map[string]any
			}) (any, error) {
				id, err := s.Start(ctx, in.Name, in.Params)
				if err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindRun, ID: id})
				return map[string]any{"id": id}, nil
			}),
		llm.NewTool("list_runs", "実行の一覧を新しい順に返す。task を書くとそのタスクの実行だけ",
			llm.Object([]any{}, map[string]any{"task": taskName}),
			func(ctx context.Context, in struct{ Task string }) (any, error) { return s.Runs(ctx, in.Task) }),
		llm.NewTool("read_run", "実行の詳細(始めたときのシナリオと引数、出力、エラーと止まった位置、記録)", byID,
			func(ctx context.Context, in idInput) (any, error) { return s.Run(ctx, in.ID) }),
		llm.NewTool("read_investigation",
			"失敗した実行を調査係が調べた結果(原因 cause、直し方 fix、勧める手 action: edit・retry・manual、直したタスク proposal)。"+
				"state が pending ならまだ調べている最中、failed なら調べられなかった(error に理由)", byID,
			func(ctx context.Context, in idInput) (any, error) { return s.Investigation(ctx, in.ID) }),
		llm.NewTool("apply_fix", "調査係が出した直したタスク(proposal)を、そのタスクの承認待ちの下書きとして置く。利用者が直すよう頼んだときだけ使う。"+
			"承認のカードを利用者に見せ、データの流れ(flows)を返す", byID,
			func(ctx context.Context, in idInput) (any, error) {
				task, rev, err := s.ApplyFix(ctx, in.ID)
				if err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindTask, ID: task})
				return map[string]any{"task": task, "version": rev.Version, "flows": rev.Flows}, nil
			}),
		llm.NewTool("resume_run", "失敗したか止めた実行を、始めたときのシナリオのまま、記録から続きを動かす。利用者が動かし直すよう頼んだときだけ使う。"+
			"実行のカードを利用者に見せる", byID,
			func(ctx context.Context, in idInput) (any, error) {
				if err := s.Resume(ctx, in.ID); err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindRun, ID: in.ID})
				return "続きから動かし始めました", nil
			}),
		llm.NewTool("skip_run", "失敗したか止めた実行を、続けずに見送る。続きは動かせなくなる。利用者が見送るよう頼んだときだけ使う", byID,
			func(ctx context.Context, in idInput) (any, error) {
				if err := s.Skip(ctx, in.ID); err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindRun, ID: in.ID})
				return "見送りました", nil
			}),
		llm.NewTool("show_run", "実行のカード(状態・出力・エラー)を、この答えに添えて利用者に見せる", byID,
			func(ctx context.Context, in idInput) (any, error) {
				if err := s.RunExists(ctx, in.ID); err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindRun, ID: in.ID})
				return "添えました", nil
			}),
		llm.NewTool("request_secret",
			"秘密情報(パスワードや API キー)の入力欄を、この答えに添えて利用者に見せる。値は利用者が保管庫へ直接入れ、会話にもコーディネーターにも渡らない。"+
				"シナリオでは {\"$secret\": name} で指し、origin のページにだけ入力できる",
			llm.Object([]any{"origin", "name"}, map[string]any{
				"origin": map[string]any{"type": "string", "description": "入力先のオリジン(例: https://example.com)"},
				"name":   map[string]any{"type": "string", "minLength": 1, "description": "秘密情報の名前(例: password)"},
			}),
			func(ctx context.Context, in struct{ Origin, Name string }) (any, error) {
				o, err := origin.Of(in.Origin)
				if err != nil {
					return nil, err
				}
				registered, err := s.Secrets(ctx)
				if err != nil {
					return nil, err
				}
				t.attach(Ref{Kind: KindSecret, Origin: o, Name: in.Name})
				if slices.Contains(registered, store.SecretName{Origin: o, Name: in.Name}) {
					return "登録済みです(入れ直す欄を添えました)", nil
				}
				return "入力欄を添えました", nil
			}),
		llm.NewTool("read_settings", "設定(LLM の接続先、MCP サーバーなど)。秘密情報は名前だけで、値は入っていない", nothing,
			func(ctx context.Context, _ struct{}) (any, error) { return s.Settings(ctx) }),
	}
}

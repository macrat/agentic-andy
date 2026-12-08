package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	goio "io"
	"os"
	"sync/atomic"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/app"
)

// serve はタスクをスケジュールに沿って実行し、標準入出力で MCP サーバーとして CLI と同じ機能を出す。
// MCP のクライアントがつないでいた(標準入力がパイプか、何か送ってきていた)なら、クライアントが閉じたら終わる
// (クライアントが何も送らずに落ちても、ロックを持って残り続けない)。標準入力がない(常駐のサービスで /dev/null や
// 閉じたものになっているなど)なら、止められるまでタスクを実行し続ける。
// MCP の操作は利用者が CLI で行うのと同じ扱いで、承認を求めない。秘密情報の値は出さない。
func serve(ctx context.Context, a *app.App, io IO) error {
	if err := a.Start(); err != nil {
		return err
	}
	in := &watchedReader{r: io.In}
	err := NewMCPServer(a).Run(ctx, &mcp.IOTransport{Reader: goio.NopCloser(in), Writer: nopWriteCloser{io.Out}})
	if !in.got.Load() && !isPipe(io.In) {
		<-ctx.Done() // 標準入力がない。読めなかったエラー(閉じた標準入力など)も、標準入力がないものとする
		return nil
	}
	if err != nil && !errors.Is(err, goio.EOF) && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// isPipe は、r がパイプかソケット(MCP のクライアントがつなぐもの)か。
func isPipe(r goio.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0
}

// watchedReader は、何か読んだかを覚える。
type watchedReader struct {
	r   goio.Reader
	got atomic.Bool
}

func (w *watchedReader) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if n > 0 {
		w.got.Store(true)
	}
	return n, err
}

// nopWriteCloser は、MCP の接続が閉じても標準出力を閉じない。
type nopWriteCloser struct{ goio.Writer }

func (nopWriteCloser) Close() error { return nil }

type scenarioArg struct {
	Scenario json.RawMessage `json:"scenario" jsonschema:"シナリオ"`
}

type checkArg struct {
	scenarioArg
	Triggers []app.Trigger `json:"triggers,omitempty"`
}

type secretArg struct {
	Origin string `json:"origin" jsonschema:"オリジン(例: https://example.com)"`
	Name   string `json:"name"`
}

type secretSetArg struct {
	secretArg
	Value string `json:"value"`
}

type runsArg struct {
	TaskID string `json:"task_id,omitempty"`
}

func result(v any, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		var pe *app.ProblemsError
		text := err.Error()
		if errors.As(err, &pe) {
			b, _ := json.MarshalIndent(pe.Report, "", "  ")
			text += "\n" + string(b)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func tool[In any](s *mcp.Server, name, desc string, fn func(context.Context, In) (any, error)) {
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc, InputSchema: agent.JSONSchema[In]()}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		return result(fn(ctx, in))
	})
}

// NewMCPServer は CLI と同じ機能を持つ MCP サーバー。
func NewMCPServer(a *app.App) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "agentic-andy", Version: "1"}, nil)
	tool(s, "check_scenario", "シナリオ(と起動のきっかけ)を静的チェックし、エラー・読むもの・送るものを返す", func(ctx context.Context, in checkArg) (any, error) {
		_, rep := a.Check(in.Scenario, in.Triggers)
		return rep, nil
	})
	tool(s, "run_scenario", "シナリオを 1 回実行し、終わるまで待って結果を返す", func(ctx context.Context, in scenarioArg) (any, error) {
		r, err := a.RunScenario(ctx, in.Scenario)
		if err != nil {
			return nil, err
		}
		r.Scenario = nil
		return r, nil
	})
	tool(s, "task_list", "タスクの一覧", func(ctx context.Context, _ struct{}) (any, error) { return a.TaskRows() })
	tool(s, "task_get", "タスクの詳細", func(ctx context.Context, in app.TaskIDArgs) (any, error) { return a.TaskView(in.ID) })
	tool(s, "task_add", "タスクを追加する", func(ctx context.Context, in app.TaskSpec) (any, error) {
		return a.SaveTask(app.AuthorHuman, "", in)
	})
	tool(s, "task_update", "タスクを変更する(項目はすべて渡す)", func(ctx context.Context, in app.UpdateTaskArgs) (any, error) {
		return a.UpdateTask(app.AuthorHuman, in)
	})
	tool(s, "task_delete", "タスクを削除する", func(ctx context.Context, in app.TaskIDArgs) (any, error) {
		_, err := a.DeleteTask(app.AuthorHuman, in.ID)
		return "削除しました", err
	})
	tool(s, "task_set_enabled", "タスクを有効・無効にする", func(ctx context.Context, in app.EnabledArgs) (any, error) {
		_, err := a.SetEnabled(app.AuthorHuman, in.ID, in.Enabled)
		return "変更しました", err
	})
	tool(s, "task_runs", "実行記録の一覧(新しい順)。task_id を渡すとそのタスクだけ", func(ctx context.Context, in runsArg) (any, error) {
		return a.Runs(in.TaskID, 100)
	})
	tool(s, "run_log", "実行ログ(ステップごとの記録)", func(ctx context.Context, in app.RunIDArgs) (any, error) { return a.RunView(in.RunID) })
	tool(s, "secret_list", "秘密情報の一覧(オリジンと名前だけ。値は返さない)", func(ctx context.Context, _ struct{}) (any, error) { return a.Secrets() })
	tool(s, "secret_set", "秘密情報を追加するか、値を変える", func(ctx context.Context, in secretSetArg) (any, error) {
		return fmt.Sprintf("%s の %s を保存しました", in.Origin, in.Name), a.SetSecret(in.Origin, in.Name, in.Value)
	})
	tool(s, "secret_delete", "秘密情報を削除する", func(ctx context.Context, in secretArg) (any, error) {
		return "削除しました", a.DeleteSecret(in.Origin, in.Name)
	})
	return s
}

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/store"
)

// serve はタスクをスケジュールに沿って実行し、標準入出力で MCP サーバーとして CLI と同じ機能を出す。
// MCP の操作は利用者が CLI で行うのと同じ扱いで、承認を求めない。秘密情報の値は出さない。
func serve(ctx context.Context, a *app.App, io IO) error {
	if err := a.Start(); err != nil {
		return err
	}
	s := NewMCPServer(a)
	err := s.Run(ctx, &mcp.IOTransport{Reader: nopCloser{io.In}, Writer: nopWriteCloser{io.Out}})
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

type nopCloser struct {
	r interface{ Read([]byte) (int, error) }
}

func (n nopCloser) Read(b []byte) (int, error) { return n.r.Read(b) }
func (nopCloser) Close() error                 { return nil }

type nopWriteCloser struct {
	w interface{ Write([]byte) (int, error) }
}

func (n nopWriteCloser) Write(b []byte) (int, error) { return n.w.Write(b) }
func (nopWriteCloser) Close() error                  { return nil }

type idArg struct {
	ID string `json:"id" jsonschema:"タスクの ID"`
}

type runIDArg struct {
	RunID string `json:"run_id" jsonschema:"実行の ID"`
}

type taskArg struct {
	ID             string         `json:"id,omitempty" jsonschema:"変更するタスクの ID(task_update のとき)"`
	Title          string         `json:"title"`
	Description    string         `json:"description"`
	Scenario       map[string]any `json:"scenario" jsonschema:"シナリオ"`
	Triggers       []app.Trigger  `json:"triggers"`
	BrowserVisible bool           `json:"browserVisible,omitempty"`
}

func (t taskArg) spec() (app.TaskSpec, error) {
	b, err := json.Marshal(t.Scenario)
	return app.TaskSpec{Title: t.Title, Description: t.Description, Scenario: b, Triggers: t.Triggers, BrowserVisible: t.BrowserVisible}, err
}

type scenarioArg struct {
	Scenario map[string]any `json:"scenario" jsonschema:"シナリオ"`
	Triggers []app.Trigger  `json:"triggers,omitempty"`
}

type secretArg struct {
	Origin string `json:"origin" jsonschema:"オリジン(例: https://example.com)"`
	Name   string `json:"name"`
	Value  string `json:"value,omitempty" jsonschema:"値(secret_set のとき)"`
}

type enabledArg struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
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
	mcp.AddTool(s, &mcp.Tool{Name: name, Description: desc}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		return result(fn(ctx, in))
	})
}

// NewMCPServer は CLI と同じ機能を持つ MCP サーバー。
func NewMCPServer(a *app.App) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "agentic-andy", Version: "1"}, nil)
	tool(s, "check_scenario", "シナリオ(と起動のきっかけ)を静的チェックし、誤り・読むもの・送るものを返す", func(ctx context.Context, in scenarioArg) (any, error) {
		b, err := json.Marshal(in.Scenario)
		if err != nil {
			return nil, err
		}
		_, rep := a.Check(b, in.Triggers)
		return rep, nil
	})
	tool(s, "run_scenario", "シナリオを 1 回実行し、終わるまで待って結果を返す", func(ctx context.Context, in scenarioArg) (any, error) {
		b, err := json.Marshal(in.Scenario)
		if err != nil {
			return nil, err
		}
		r, err := a.RunScenario(ctx, b)
		if err != nil {
			return nil, err
		}
		r.Scenario = nil
		return r, nil
	})
	tool(s, "task_list", "タスクの一覧", func(ctx context.Context, _ struct{}) (any, error) { return a.TaskViews() })
	tool(s, "task_get", "タスクの詳細", func(ctx context.Context, in idArg) (any, error) { return a.TaskView(in.ID) })
	tool(s, "task_add", "タスクを追加する", func(ctx context.Context, in taskArg) (any, error) {
		spec, err := in.spec()
		if err != nil {
			return nil, err
		}
		return a.SaveTask(app.AuthorHuman, "", spec)
	})
	tool(s, "task_update", "タスクを変更する(項目はすべて渡す)", func(ctx context.Context, in taskArg) (any, error) {
		if in.ID == "" {
			return nil, errors.New("id を渡してください")
		}
		spec, err := in.spec()
		if err != nil {
			return nil, err
		}
		return a.SaveTask(app.AuthorHuman, in.ID, spec)
	})
	tool(s, "task_delete", "タスクを削除する", func(ctx context.Context, in idArg) (any, error) {
		_, err := a.DeleteTask(app.AuthorHuman, in.ID)
		return "削除しました", err
	})
	tool(s, "task_set_enabled", "タスクを有効・無効にする", func(ctx context.Context, in enabledArg) (any, error) {
		_, err := a.SetEnabled(app.AuthorHuman, in.ID, in.Enabled)
		return "変更しました", err
	})
	tool(s, "task_runs", "実行記録の一覧(新しい順)。task_id を渡すとそのタスクだけ", func(ctx context.Context, in runsArg) (any, error) {
		runs, err := a.DB.Runs(in.TaskID, 100)
		for _, r := range runs {
			r.Scenario = nil
		}
		if runs == nil {
			runs = []*store.Run{}
		}
		return runs, err
	})
	tool(s, "run_log", "実行ログ(手順ごとの記録)", func(ctx context.Context, in runIDArg) (any, error) { return a.RunView(in.RunID) })
	tool(s, "secret_list", "秘密情報の一覧(オリジンと名前だけ。値は返さない)", func(ctx context.Context, _ struct{}) (any, error) { return a.DB.Secrets() })
	tool(s, "secret_set", "秘密情報を追加するか、値を変える", func(ctx context.Context, in secretArg) (any, error) {
		return fmt.Sprintf("%s の %s を保存しました", in.Origin, in.Name), a.SetSecret(in.Origin, in.Name, in.Value)
	})
	tool(s, "secret_delete", "秘密情報を削除する", func(ctx context.Context, in secretArg) (any, error) {
		return "削除しました", a.DeleteSecret(in.Origin, in.Name)
	})
	return s
}

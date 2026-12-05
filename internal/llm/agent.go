package llm

import (
	"context"
	"encoding/json"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// Tool は LLM に渡すツール。
type Tool struct {
	Name        string
	Description string
	// Schema は入力の JSON Schema(type が object のもの)。入力はこれで確かめてから Run に渡す。
	Schema map[string]any
	// Run はツールを動かす。返した値は JSON にして LLM に返す。エラーは文にして LLM に返し、直させる。
	Run func(ctx context.Context, input json.RawMessage) (any, error)
}

// NewTool は、入力を T に読んでから run に渡すツールを作る。入力は schema で確かめてから渡す。
func NewTool[T any](name, description string, schema map[string]any, run func(ctx context.Context, in T) (any, error)) Tool {
	return Tool{Name: name, Description: description, Schema: schema, Run: func(ctx context.Context, input json.RawMessage) (any, error) {
		var in T
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, err
		}
		return run(ctx, in)
	}}
}

// Object は、ツールの入力の JSON Schema(決まったプロパティだけを持つオブジェクト)。
func Object(required []any, properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
}

// Agent は、ツールを使いながら会話に答える LLM。
type Agent struct {
	// Settings は設定。節 llm の接続先を使う。
	Settings map[string]json.RawMessage
	Secrets  secrets.Store
	// Model は `プロバイダ/モデル名`。空なら設定 llm の model。
	Model string
}

// Run は会話の続きの発言を作る。LLM が呼んだツールはその場で動かし、結果を返す。エラーから API キーを伏せる。
func (a Agent) Run(ctx context.Context, system string, turns []Turn, tools []Tool) (string, error) {
	env := &op.Env{Settings: a.Settings, Secrets: a.Secrets}
	text, err := Generate(ctx, env, a.Model, Request{System: system, Turns: turns, Tools: tools})
	if err != nil {
		return "", env.Redact(err)
	}
	return text, nil
}

// tool は、入力の JSON Schema を読んだツール。
type tool struct {
	Tool
	schema *schema.Schema
}

// callTool は LLM が呼んだツールを動かし、LLM に返す文と、失敗したかを返す。
// 出力は JSON で、失敗ならエラーの文。
func callTool(ctx context.Context, tools []tool, name string, input json.RawMessage) (string, bool) {
	for _, t := range tools {
		if t.Name != name {
			continue
		}
		output, err := runTool(ctx, t, input)
		if err != nil {
			return err.Error(), true
		}
		return output, false
	}
	return "ないツールです: " + name, true
}

func runTool(ctx context.Context, t tool, input json.RawMessage) (string, error) {
	if _, err := t.schema.Decode(input, "入力"); err != nil {
		return "", err
	}
	output, err := t.Run(ctx, input)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(output)
	return string(b), err
}

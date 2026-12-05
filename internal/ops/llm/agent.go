package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// Role は会話の発言者。
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Turn は会話の 1 つの発言。
type Turn struct {
	Role Role
	Text string
}

// Tool は LLM に渡すツール。
type Tool struct {
	Name        string
	Description string
	// Schema は入力の JSON Schema(type が object のもの)。入力はこれで確かめてから Run に渡す。
	Schema map[string]any
	// Run はツールを動かす。返した値は JSON にして LLM に返す。エラーは文にして LLM に返し、直させる。
	Run func(ctx context.Context, input json.RawMessage) (any, error)
}

// NewTool は、入力を T に読んでから run に渡すツールを作る。入力は Agent が schema で確かめてから渡す。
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

// Run は会話の続きの発言を作る。LLM が呼んだツールはその場で動かし、結果を返す。
// 会話は user の発言で終わる。同じ発言者が続く発言はつなぎ、assistant から始まるなら前に user の発言を足す。
func (a Agent) Run(ctx context.Context, system string, turns []Turn, tools []Tool) (string, error) {
	env := &op.Env{Settings: a.Settings, Secrets: a.Secrets}
	settings, err := load(env)
	if err != nil {
		return "", err
	}
	api, r, err := resolve(ctx, env, settings, a.Model)
	if err != nil {
		return "", err
	}
	r.system, r.turns = system, normalize(turns)
	for _, t := range tools {
		compiled, err := compileSchema(t.Schema)
		if err != nil {
			return "", fmt.Errorf("ツール %s の入力の%w", t.Name, err)
		}
		r.tools = append(r.tools, tool{t, compiled})
	}
	text, err := api.generate(ctx, r)
	if err != nil {
		return "", env.Redact(err)
	}
	return text, nil
}

// normalize は、会話を user から始まり user と assistant が交互に並ぶ形にする。どの API もこの形なら受け付ける。
func normalize(turns []Turn) []Turn {
	var out []Turn
	for _, t := range turns {
		if t.Role != Assistant {
			t.Role = User
		}
		if len(out) == 0 && t.Role == Assistant {
			out = append(out, Turn{Role: User, Text: "(会話の始まり)"})
		}
		if n := len(out); n > 0 && out[n-1].Role == t.Role {
			out[n-1].Text += "\n\n" + t.Text
			continue
		}
		out = append(out, t)
	}
	return out
}

// tool は、入力の JSON Schema を読んだツール。
type tool struct {
	Tool
	schema *schema.Schema
}

// resolve は `プロバイダ/モデル名`(空なら設定の既定)の API の種類と、接続先と API キーを決めた問い合わせを返す。
func resolve(ctx context.Context, env *op.Env, settings Settings, id string) (api, request, error) {
	if id == "" {
		id = settings.Model
	}
	name, model, ok := strings.Cut(id, "/")
	if !ok {
		return api{}, request{}, errors.New("model を書くか、設定 llm の model に既定のモデルを書いてください")
	}
	p, ok := settings.Providers[name]
	if !ok {
		return api{}, request{}, fmt.Errorf("設定 llm の providers にプロバイダ %s がありません", name)
	}
	key, err := apiKey(ctx, env, p.APIKey, p.BaseURL)
	if err != nil {
		return api{}, request{}, err
	}
	return apis[p.Type], request{baseURL: p.BaseURL, apiKey: key, model: model, maxTokens: p.MaxTokens}, nil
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
	if _, err := decodeValid(input, t.schema, "入力"); err != nil {
		return "", err
	}
	output, err := t.Run(ctx, input)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(output)
	return string(b), err
}

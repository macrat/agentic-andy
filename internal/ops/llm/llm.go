// Package llm は LLM に文章や構造化した値を作らせる操作と、Jev に判定させる操作。
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
)

var modelID = map[string]any{"type": "string", "pattern": "^[a-z0-9-]+/.+$"}

var baseURL = map[string]any{"type": "string", "pattern": "^https?://"}

// Settings は設定の節 llm。
//
// API キーは、接続先のオリジンに api-key という名前で登録した秘密情報を使う。なければ送らない。
type Settings struct {
	// Model は、シナリオで model を省いたときに使うモデル。
	Model string `json:"model"`
	// Providers は `プロバイダ/モデル名` のプロバイダ。anthropic・openai・google は書かなくても公式の接続先で使える。
	Providers map[string]Provider `json:"providers"`
	Jev       Jev                 `json:"jev"`
}

// Provider は LLM の接続先。
type Provider struct {
	// Type は API の種類。openai は Chat Completions で、OpenAI 互換のサーバー(Ollama など)にも使う。
	Type string `json:"type"`
	// BaseURL は SDK のベース URL。省くと種類ごとの公式の接続先。
	BaseURL string `json:"baseURL"`
	// MaxTokens は出力の上限。省くと Anthropic は 16384、ほかは API の既定値。
	MaxTokens int64 `json:"maxTokens"`
}

// Jev は TypeSafe AI の System One の接続先。
type Jev struct {
	BaseURL string `json:"baseURL"`
	Model   string `json:"model"`
}

var question = map[string]any{
	"anyOf": []any{
		map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"type", "instructions"},
			"properties": map[string]any{
				"type":         map[string]any{"const": "boolean"},
				"instructions": map[string]any{"type": "string"},
				"criteria": map[string]any{"type": "object", "additionalProperties": false, "required": []any{"true", "false"}, "properties": map[string]any{
					"true":  map[string]any{"type": "string"},
					"false": map[string]any{"type": "string"},
				}},
			},
		},
		map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"type", "instructions", "criteria"},
			"properties": map[string]any{
				"type":         map[string]any{"const": "choice"},
				"instructions": map[string]any{"type": "string"},
				"criteria":     map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
			},
		},
		map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"type", "instructions", "criteria"},
			"properties": map[string]any{
				"type":         map[string]any{"const": "score"},
				"instructions": map[string]any{"type": "string"},
				"criteria":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 2, "maxItems": 10},
			},
		},
	},
}

// Family は LLM と Jev の操作。
var Family = op.Family{
	Section: "llm",
	SettingsSchema: map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{
			"model": modelID,
			"providers": map[string]any{
				"type":          "object",
				"propertyNames": map[string]any{"pattern": "^[a-z0-9-]+$"},
				"additionalProperties": map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"type"},
					"properties": map[string]any{
						"type":      map[string]any{"enum": slices.Sorted(maps.Keys(apis))},
						"baseURL":   baseURL,
						"maxTokens": map[string]any{"type": "integer", "minimum": 1},
					},
				},
			},
			"jev": map[string]any{
				"type": "object", "additionalProperties": false,
				"properties": map[string]any{"baseURL": baseURL, "model": op.NonEmptyString},
			},
		},
	},
	Specs: []*op.Spec{
		{
			Name:   "llm",
			Output: "schema があればそれに合う値、なければ文字列",
			Args: []*op.Arg{
				{Name: "prompt", Description: "指示。文字列以外は JSON にする"},
				{Name: "input", Optional: true, Description: "指示の後ろに付ける材料。文字列以外は JSON にする"},
				{Name: "schema", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "object"},
					Check: func(v any) error {
						_, err := compileSchema(v)
						return err
					},
					Description: "出力の JSON Schema"},
				{Name: "model", Kind: op.Literal, Optional: true, Schema: modelID,
					Description: "`プロバイダ/モデル名`(例: anthropic/claude-sonnet-5-5)。省くと設定の既定のモデル"},
			},
			Run: generate,
		},
		{
			Name: "jev",
			Output: `{ answers: { キー: boolean なら { type: "boolean", probability }、choice なら { type: "choice", choice, confidence, probabilities }、` +
				`score なら { type: "score", score(段階の番号の確率による平均), confidence, probabilities } } }`,
			Args: []*op.Arg{
				{Name: "state", Description: "判定する対象"},
				{Name: "questions", Kind: op.Literal, Description: "キーごとの問い",
					Schema: map[string]any{"type": "object", "minProperties": 1, "additionalProperties": question}},
			},
			Run: judge,
		},
	},
}

// load は設定 llm を読み、省いたところを既定値で埋める。
func load(env *op.Env) (Settings, error) {
	settings, err := op.Settings[Settings](env, "llm")
	if err != nil {
		return settings, err
	}
	providers := map[string]Provider{}
	for name := range apis {
		providers[name] = Provider{Type: name}
	}
	maps.Copy(providers, settings.Providers)
	for name, p := range providers {
		if p.BaseURL == "" {
			p.BaseURL = apis[p.Type].baseURL
			providers[name] = p
		}
	}
	settings.Providers = providers
	if settings.Jev.BaseURL == "" {
		settings.Jev.BaseURL = "https://api.typesafe.ai/v1"
	}
	if settings.Jev.Model == "" {
		settings.Jev.Model = "jev-latest"
	}
	return settings, nil
}

func generate(ctx context.Context, c *op.Call) (any, error) {
	settings, err := load(c.Env)
	if err != nil {
		return nil, err
	}
	id := settings.Model
	if m, ok := c.Args["model"].(string); ok {
		id = m
	}
	name, model, ok := strings.Cut(id, "/")
	if !ok {
		return nil, errors.New("model を書くか、設定 llm の model に既定のモデルを書いてください")
	}
	p, ok := settings.Providers[name]
	if !ok {
		return nil, fmt.Errorf("設定 llm の providers にプロバイダ %s がありません", name)
	}
	sch, _ := c.Args["schema"].(map[string]any)
	var compiled *schema.Schema
	if sch != nil {
		if compiled, err = compileSchema(sch); err != nil {
			return nil, err
		}
	}
	key, err := apiKey(ctx, c, p.BaseURL)
	if err != nil {
		return nil, err
	}
	prompt := c.String("prompt")
	if _, ok := c.Args["input"]; ok {
		prompt += "\n\n" + c.String("input")
	}
	text, err := apis[p.Type].generate(ctx, request{
		baseURL: p.BaseURL, apiKey: key, model: model, prompt: prompt, schema: sch, maxTokens: p.MaxTokens,
	})
	if err != nil || compiled == nil {
		return text, err
	}
	return parse(text, compiled)
}

func compileSchema(v any) (*schema.Schema, error) {
	s, err := schema.Compile(v)
	if err != nil {
		return nil, fmt.Errorf("JSON Schema として読めません: %w", err)
	}
	return s, nil
}

// parse は LLM が出した JSON を読み、schema に合うかを確かめる。
func parse(text string, compiled *schema.Schema) (any, error) {
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("LLM の出力が JSON として読めません: %w", err)
	}
	if errs := compiled.Validate(v, ""); len(errs) > 0 {
		return nil, fmt.Errorf("LLM の出力が schema に合いません: %w", errs)
	}
	return v, nil
}

func judge(ctx context.Context, c *op.Call) (any, error) {
	settings, err := load(c.Env)
	if err != nil {
		return nil, err
	}
	jev := settings.Jev
	key, err := apiKey(ctx, c, jev.BaseURL)
	if err != nil {
		return nil, err
	}
	// System One が受け付ける state は文字列・オブジェクト・配列だけ。
	state := c.Args["state"]
	switch state.(type) {
	case string, map[string]any, []any:
	default:
		state = expr.Text(state)
	}
	answers, err := decide(ctx, jev.BaseURL, key, jev.Model, state, c.Args["questions"].(map[string]any))
	if err != nil {
		return nil, err
	}
	return map[string]any{"answers": answers}, nil
}

// apiKey は接続先のオリジンに登録した API キー。なければ空。
func apiKey(ctx context.Context, c *op.Call, baseURL string) (string, error) {
	key, err := c.Secret(ctx, baseURL, "api-key")
	if errors.Is(err, secrets.ErrNotFound) {
		return "", nil
	}
	return key, err
}

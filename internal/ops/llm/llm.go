// Package llm は、LLM に文章や構造化した値を作らせる操作と、Jev に判定させる操作。
// LLM への問い合わせは internal/llm が受け持つ。
package llm

import (
	"context"
	"fmt"
	"io"
	"maps"

	"github.com/macrat/agentic-andy/internal/expr"
	client "github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
)

// Jev は TypeSafe AI の System One の接続先。設定の節 llm の jev に書く。
type Jev struct {
	BaseURL string `json:"baseURL"`
	Model   string `json:"model"`
	// APIKey は API キーの秘密情報。BaseURL のオリジンで引く。省くと送らない。
	APIKey op.Value `json:"apiKey,omitzero"`
}

func settingsSchema() map[string]any {
	properties := maps.Clone(client.SettingsProperties)
	properties["jev"] = map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{"baseURL": client.BaseURL, "model": op.NonEmptyString, "apiKey": op.SecretSchema},
	}
	return map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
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
	Section:        client.Section,
	SettingsSchema: settingsSchema(),
	Specs: []*op.Spec{
		{
			Name:      "llm",
			Traceless: true,
			Output:    "schema があればそれに合う値、なければ文字列",
			Args: []*op.Arg{
				{Name: "prompt", Description: "指示。文字列以外は JSON にする"},
				{Name: "input", Optional: true, Description: "指示の後ろに付ける材料。文字列以外は JSON にする"},
				{Name: "files", Optional: true, Reads: true,
					Schema: map[string]any{"type": "array", "items": op.NonEmptyString, "minItems": 1},
					Description: "LLM に直接見せる PDF か画像(PNG・JPEG・GIF・WebP)の、作業フォルダからのパスの配列。" +
						"スキャンした PDF のように文字を取り出せないもの(pdf.text が空を返すもの)を読ませるときに使う。1 つ 20 MB まで"},
				{Name: "schema", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "object"},
					Check: func(v any) error {
						_, err := compileSchema(v)
						return err
					},
					Description: "出力の JSON Schema"},
				{Name: "model", Kind: op.Literal, Optional: true, Schema: client.ModelID,
					Description: "`プロバイダ/モデル名`(例: anthropic/claude-sonnet-5-5)。省くと設定の既定のモデル"},
			},
			Run: generate,
		},
		{
			Name:      "jev",
			Traceless: true,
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

func generate(ctx context.Context, c *op.Call) (any, error) {
	model, _ := c.Args["model"].(string)
	sch, _ := c.Args["schema"].(map[string]any)
	var compiled *schema.Schema
	if sch != nil {
		var err error
		if compiled, err = compileSchema(sch); err != nil {
			return nil, err
		}
	}
	prompt := c.String("prompt")
	if _, ok := c.Args["input"]; ok {
		prompt += "\n\n" + c.String("input")
	}
	files, err := readFiles(c)
	if err != nil {
		return nil, err
	}
	text, err := client.Generate(ctx, c.Env, model, client.Request{Turns: []client.Turn{{Role: client.User, Text: prompt, Files: files}}, Schema: sch})
	if err != nil || compiled == nil {
		return text, err
	}
	return compiled.Decode([]byte(text), "LLM の出力")
}

// readFiles は引数 files のファイルを作業フォルダから読む。
func readFiles(c *op.Call) ([]client.File, error) {
	paths, _ := c.Args["files"].([]any)
	var files []client.File
	for _, p := range paths {
		name := p.(string)
		f, err := c.Env.Workdir.Open(name)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, client.MaxFileSize+1))
		f.Close()
		if err != nil {
			return nil, err
		}
		file, err := client.NewFile(name, data)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func compileSchema(v any) (*schema.Schema, error) {
	s, err := schema.Compile(v)
	if err != nil {
		return nil, fmt.Errorf("JSON Schema として読めません: %w", err)
	}
	return s, nil
}

func judge(ctx context.Context, c *op.Call) (any, error) {
	settings, err := op.Settings[struct {
		Jev Jev `json:"jev"`
	}](c.Env, client.Section)
	if err != nil {
		return nil, err
	}
	jev := settings.Jev
	if jev.BaseURL == "" {
		jev.BaseURL = "https://api.typesafe.ai/v1"
	}
	if jev.Model == "" {
		jev.Model = "jev-latest"
	}
	key, err := jev.APIKey.Reveal(ctx, c.Env, jev.BaseURL)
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

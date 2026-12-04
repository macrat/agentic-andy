// Package llm は LLM に文章や構造化した値を作らせる操作と、Jev に判定させる操作。
package llm

import "github.com/macrat/agentic-andy/internal/op"

var question = map[string]any{
	"anyOf": []any{
		map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"type", "instructions"},
			"properties": map[string]any{
				"type":         map[string]any{"const": "boolean"},
				"instructions": map[string]any{"type": "string"},
				"criteria": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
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
	// SettingsSchema は実装と一緒に決める。
	SettingsSchema: map[string]any{"type": "object"},
	Specs: []*op.Spec{
		{
			Name:   "llm",
			Output: "schema があればそれに合う値、なければ文字列",
			Args: []*op.Arg{
				{Name: "prompt", Description: "指示。文字列以外は JSON にする"},
				{Name: "input", Optional: true, Description: "指示の後ろに付ける材料。文字列以外は JSON にする"},
				{Name: "schema", Kind: op.Literal, Optional: true, Description: "出力の JSON Schema"},
				{Name: "model", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "string", "pattern": "^[a-z0-9-]+/.+$"},
					Description: "`プロバイダ/モデル名`(例: anthropic/claude-sonnet-5-5)。省くと設定の既定のモデル"},
			},
			Run: op.Unimplemented,
		},
		{
			Name:   "jev",
			Output: `{ answers: { キー: boolean なら { probability }、choice なら { choice, probabilities? }、score なら { score, probabilities? }。答えられないと { type: "refusal" } } }`,
			Args: []*op.Arg{
				{Name: "state", Description: "判定する対象"},
				{Name: "questions", Kind: op.Literal, Description: "キーごとの問い",
					Schema: map[string]any{"type": "object", "minProperties": 1, "additionalProperties": question}},
			},
			Run: op.Unimplemented,
		},
	},
}

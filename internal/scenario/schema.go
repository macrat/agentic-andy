package scenario

import (
	"maps"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
)

type obj = map[string]any

func ref(name string) obj { return obj{"$ref": "#/$defs/" + name} }

func spec(c *op.Catalog, name string) *op.Spec {
	s, _ := c.Spec(name)
	return s
}

func describe(s obj, description string) obj {
	out := maps.Clone(s)
	if out == nil {
		out = obj{}
	}
	if description != "" {
		out["description"] = description
	}
	return out
}

func strict(properties obj, required ...string) obj {
	s := obj{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// oneOfRequired は、keys のちょうど 1 つを持つことを s に足す。
func oneOfRequired(s obj, keys ...string) obj {
	var cases []any
	for _, k := range keys {
		cases = append(cases, obj{"required": []any{k}})
	}
	s["oneOf"] = cases
	return s
}

func names(value obj) obj {
	return obj{
		"type":                 "object",
		"propertyNames":        obj{"pattern": "^" + expr.NamePattern + "$"},
		"additionalProperties": value,
	}
}

// Schema はタスクを書くための JSON Schema を返す。LLM に渡す。
// 読み込みは LoadTask が行い、このスキーマと同じ決まりで、より詳しい位置と文で誤りを返す。
func Schema(catalog *op.Catalog) map[string]any {
	name := obj{"type": "string", "pattern": "^" + expr.NamePattern + "$"}
	id := describe(name, "ステップ ID。後のステップから出力を参照する名前で、実行の記録とエラーの報告にも使う")
	steps := ref("Steps")

	stepsOf := []any{}
	for _, opName := range catalog.Names() {
		stepsOf = append(stepsOf, opStepSchema(spec(catalog, opName), id))
	}
	block := strict(obj{
		"steps":  steps,
		"output": describe(ref("Expr"), "ブロックの最後に評価する値"),
	}, "steps")
	stepsOf = append(stepsOf,
		describe(strict(obj{
			"id":   id,
			"if":   describe(ref("Expr"), "true か false"),
			"then": describe(ref("Block"), "true のときに動かす"),
			"else": describe(ref("Block"), "false のときに動かす"),
		}, "id", "if", "then"), "条件で枝を選ぶ。出力: 動いた枝の output(else がなく false なら null)"),
		describe(strict(obj{
			"id":          id,
			"foreach":     describe(ref("Expr"), "配列"),
			"as":          describe(name, "steps と output の中で要素を指す名前"),
			"concurrency": obj{"type": "integer", "minimum": 1, "description": "同時に動かす回数。省くと 1。2 以上ならブラウザ操作は使えない"},
			"steps":       steps,
			"output":      describe(ref("Expr"), "各回の最後に評価する値"),
		}, "id", "foreach", "as", "steps"), "配列の各要素について steps を動かす。出力: 各回の output の配列"),
		describe(strict(obj{
			"id":    id,
			"while": describe(ref("Expr"), "各回の前に評価し、false なら終える"),
			"state": describe(ref("Expr"), "状態の初期値"),
			"as":    describe(name, "while・steps・next の中で状態を指す名前"),
			"steps": steps,
			"next":  describe(ref("Expr"), "各回の最後に評価し、次の状態にする"),
		}, "id", "while", "state", "as", "steps", "next"), "条件が true の間繰り返す。出力: 最後の状態"),
		describe(strict(obj{
			"id":   id,
			"wait": obj{"type": "string", "description": "待つ長さ。ISO 8601 の期間(例: P3D, PT30M)"},
		}, "id", "wait"), "待つ。止めても再開すれば残りだけ待つ。出力なし"),
		describe(strict(obj{
			"id":   id,
			"call": describe(name, "functions の名前"),
			"args": names(ref("Expr")),
		}, "id", "call"), "関数を呼ぶ。出力: 関数の output"),
		describe(strict(obj{
			"id":     id,
			"try":    steps,
			"output": describe(ref("Expr"), "成功したときに最後に評価する値"),
		}, "id", "try"), "失敗を値として受け止める。出力: 成功なら { ok: true, value: output の値 }、失敗なら { ok: false, error: メッセージ }。外に影響が残る操作が動いたか分からないまま止まったときは受け止めずに実行を止める"),
		describe(strict(obj{
			"id":   id,
			"fail": describe(ref("Expr"), "エラーメッセージ"),
		}, "id", "fail"), "実行をエラーで止める"),
	)

	exprOf := []any{
		obj{"type": "string"}, obj{"type": "number"}, obj{"type": "boolean"}, obj{"type": "null"},
		obj{"type": "array", "items": ref("Expr")},
		describe(strict(obj{"$ref": obj{"type": "string", "pattern": "^" + expr.NamePattern + `(\.[^.$]+)*$`}}, "$ref"),
			"名前の値。`名前.プロパティ.0` のように中を辿る。ないプロパティはエラー"),
	}
	for _, o := range expr.Operators() {
		var arg obj
		switch o.Arity {
		case 0:
			arg = ref("Expr")
		case -1:
			arg = obj{"type": "array", "items": ref("Expr")}
		default:
			arg = obj{"type": "array", "items": ref("Expr"), "minItems": o.Arity, "maxItems": o.Arity}
		}
		exprOf = append(exprOf, describe(strict(obj{o.Name: arg}, o.Name), o.Description))
	}
	exprOf = append(exprOf, obj{
		"type":                 "object",
		"propertyNames":        obj{"pattern": "^[^$]"},
		"additionalProperties": ref("Expr"),
		"description":          "値が式のオブジェクト",
	})

	procedure := obj{
		"params": describe(names(ref("Json")), "引数の名前と JSON Schema"),
		"steps":  steps,
		"output": describe(ref("Expr"), "最後に評価して返す値"),
	}
	scenario := obj{
		"origins": obj{"type": "array", "items": obj{"type": "string", "format": "uri"},
			"description": "ブラウザで開けるオリジン(例: https://example.com)。ブラウザ操作を使うなら必須"},
		"functions": describe(names(strict(procedure, "steps")), "関数。外の名前は見えず、引数で受け取る。再帰はできない"),
		"login": describe(strict(obj{
			"when": obj{"type": "string", "minLength": 1, "description": "ログインのページにだけある要素の CSS セレクタ(例: パスワードの欄)"},
			"call": describe(obj{"type": "string", "pattern": "^" + expr.NamePattern + "$"}, "ログインする関数の名前。引数を取らない。シナリオのほかの場所からは呼ばない"),
		}, "when", "call"), "ブラウザのセッションが切れたときにログインだけやり直す方法。ブラウザ操作の前後にログインのページが出ていたら、call の関数でログインし、元のページに戻って操作をやり直す。"+
			"書いたときは、最初のログインも call の関数に任せ、steps ではログインせずに目当てのページを開く"),
	}
	for k, v := range procedure {
		scenario[k] = v
	}
	s := describe(strict(obj{
		"trigger": describe(oneOfRequired(strict(obj{
			"schedule": obj{"type": "string", "description": "起動する日時の cron 式(分 時 日 月 曜日)。`CRON_TZ=Asia/Tokyo ` を前に付けるとその時間帯、なければ PC の時間帯"},
			"watch": describe(strict(obj{
				"folder":  obj{"type": "string", "minLength": 1, "description": "見張るフォルダの絶対パス"},
				"pattern": obj{"type": "string", "minLength": 1, "description": "folder からの glob(区切りは /)。** で下の階層まで見る"},
				"param":   obj{"type": "string", "pattern": "^" + expr.NamePattern + "$", "description": "作業フォルダに写したファイルのパス(folder からと同じ相対パス)を渡す引数。シナリオの params に文字列として書く"},
			}, "folder", "pattern", "param"), "folder に pattern に合うファイルが置かれるか変わり、書き込みが落ち着いたら、ファイルを作業フォルダに写して 1 ファイルにつき 1 回起動する。"+
				"見張り始めたとき(承認・有効にしたとき)にあったファイルでは起動しない。止まっている間に置かれたファイルでは、次に動き出したときに起動する"),
			"args": describe(names(ref("Json")), "起動するときにシナリオに渡す引数。シナリオの params と合わせる"),
		}), "schedule", "watch"), "自動で起動するきっかけ。schedule と watch のどちらか 1 つを書く。省くと手で起動するときだけ動く"),
		"scenario": ref("Scenario"),
	}, "scenario"), "タスク。シナリオと、それを起動するきっかけの組")
	s["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	s["$defs"] = obj{
		"Scenario": describe(strict(scenario, "steps"), "シナリオ。名前が見えるのは、引数と、同じか外側のブロックで前にあるステップの出力と、囲んでいる foreach・while の as"),
		"Steps":    obj{"type": "array", "items": ref("Step")},
		"Step":     obj{"anyOf": stepsOf},
		"Block":    block,
		"Expr":     obj{"anyOf": exprOf, "description": "式。リテラルの JSON か、`$` で始まるキー 1 つのオブジェクト(参照・演算)"},
		"Json": obj{"anyOf": []any{
			obj{"type": "string"}, obj{"type": "number"}, obj{"type": "boolean"}, obj{"type": "null"},
			obj{"type": "array", "items": ref("Json")},
			obj{"type": "object", "propertyNames": obj{"pattern": "^[^$]"}, "additionalProperties": ref("Json")},
		}, "description": "`$` で始まるキーを持たない JSON"},
		"Secret": op.SecretSchema,
	}
	return s
}

func opStepSchema(spec *op.Spec, id obj) obj {
	props := obj{}
	var required []string
	for _, a := range spec.Args {
		var s obj
		switch a.Kind {
		case op.Expr:
			s = ref("Expr")
			if a.Schema != nil {
				s = obj{"allOf": []any{ref("Expr")}, "x-value": a.Schema}
			}
		case op.Literal:
			s = a.Schema
			if s == nil {
				s = ref("Json")
			}
		case op.Fill:
			s = obj{"type": "array", "items": strict(obj{
				"selector": obj{"type": "string", "minLength": 1},
				"value":    obj{"anyOf": []any{ref("Secret"), ref("Expr")}},
			}, "selector", "value")}
		}
		d := a.Description
		if a.Kind == op.Expr && a.Schema != nil {
			d += "(評価した値は x-value の JSON Schema に合う)"
		}
		props[a.Name] = describe(s, d)
		if !a.Optional {
			required = append(required, a.Name)
		}
	}
	args := strict(props, required...)
	stepRequired := []string{"id", "op"}
	if len(required) > 0 {
		stepRequired = append(stepRequired, "args")
	}
	description := "出力: " + spec.Output
	if spec.Effect {
		description += "。外に影響が残る操作で、再開しても二重には動かさない"
	}
	return describe(strict(obj{
		"id":   id,
		"op":   obj{"const": spec.Name},
		"args": args,
	}, stepRequired...), description)
}

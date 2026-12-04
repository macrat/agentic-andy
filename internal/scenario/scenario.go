// Package scenario は、LLM が書き実行器が解釈するシナリオの JSON を定義し、読み込みと検証を受け持つ。
//
// 誤りは、LLM が直せるように、JSON Pointer の位置付きの文で返す。
package scenario

import (
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
)

// Scenario は読み込み済みのシナリオ。
type Scenario struct {
	Name string
	// Schedule は定期起動の cron 式。空なら定期起動しない。
	Schedule string
	// Origins はブラウザで開けるオリジン。
	Origins []string
	Procedure
	Functions map[string]*Procedure
}

// Procedure はシナリオと関数に共通する形。名前が見えるのは、引数と、同じか外側のブロックで前にある
// ステップの出力と、囲んでいる foreach・while の as。
type Procedure struct {
	// Path はシナリオの中の位置。シナリオなら空、関数なら /functions/名前。
	Path string
	// Params は引数の名前と JSON Schema。
	Params  map[string]any
	schemas map[string]*schema.Schema
	Steps   []Step
	// Output は最後に評価して返す値。nil なら null。
	Output expr.Expr
}

// Step はシナリオの 1 ステップ。
type Step interface {
	base() *Base
}

// Base はすべてのステップが持つもの。
type Base struct {
	ID string
	// Path はシナリオの中の位置。
	Path string
}

func (b *Base) base() *Base { return b }

// Info はステップの ID と位置を返す。
func Info(s Step) Base { return *s.base() }

// Block は、ステップの並びと、その最後に評価する値。
type Block struct {
	Steps  []Step
	Output expr.Expr
}

// OpStep は操作を呼ぶ。出力は操作の出力。
type OpStep struct {
	Base
	Op   string
	Spec *op.Spec
	// Args は引数。Literal の引数は expr.Literal、Fill の引数は値が式か expr.SecretRef の expr.Object。
	Args map[string]expr.Expr
	// Written は書いたままの引数。承認画面の送り先に使う。
	Written map[string]any
}

// IfStep は条件で枝を選ぶ。出力は動いた枝の output。else がなく条件が false なら null。
type IfStep struct {
	Base
	If   expr.Expr
	Then Block
	Else *Block
}

// ForeachStep は配列の各要素について steps を動かす。出力は各回の output の配列。
type ForeachStep struct {
	Base
	Foreach     expr.Expr
	As          string
	Concurrency int
	Steps       []Step
	Output      expr.Expr
}

// WhileStep は条件が true の間 steps を繰り返す。出力は最後の状態。
type WhileStep struct {
	Base
	While expr.Expr
	State expr.Expr
	As    string
	Steps []Step
	Next  expr.Expr
}

// WaitStep は決まった時間待つ。出力はない。
type WaitStep struct {
	Base
	Wait Duration
}

// CallStep は関数を呼ぶ。出力は関数の output。
type CallStep struct {
	Base
	Function string
	Args     map[string]expr.Expr
}

// TryStep は steps の失敗を値として受け止める。
// 出力は成功なら {ok: true, value: output の値}、失敗なら {ok: false, error: メッセージ}。
type TryStep struct {
	Base
	Try    []Step
	Output expr.Expr
}

// FailStep は実行をエラーで止める。出力はない。
type FailStep struct {
	Base
	Fail expr.Expr
}

// HasOutput は、ステップが後のステップから参照できる出力を持つか。
func HasOutput(s Step) bool {
	switch s.(type) {
	case *WaitStep, *FailStep:
		return false
	}
	return true
}

// Blocks はステップの中のステップの並び。
func Blocks(s Step) [][]Step {
	switch s := s.(type) {
	case *IfStep:
		if s.Else != nil {
			return [][]Step{s.Then.Steps, s.Else.Steps}
		}
		return [][]Step{s.Then.Steps}
	case *ForeachStep:
		return [][]Step{s.Steps}
	case *WhileStep:
		return [][]Step{s.Steps}
	case *TryStep:
		return [][]Step{s.Try}
	}
	return nil
}

// Walk はブロックの中も含めたすべてのステップを順に f に渡す。
func Walk(steps []Step, f func(Step)) {
	for _, s := range steps {
		f(s)
		for _, b := range Blocks(s) {
			Walk(b, f)
		}
	}
}

// Procedures はシナリオ本体と関数を返す。関数は名前の順。
func (s *Scenario) Procedures() []*Procedure {
	out := []*Procedure{&s.Procedure}
	for _, name := range sortedKeys(s.Functions) {
		out = append(out, s.Functions[name])
	}
	return out
}

// ParamSchema は引数の JSON Schema のコンパイル済みのもの。
func (p *Procedure) ParamSchema(name string) *schema.Schema { return p.schemas[name] }

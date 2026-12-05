// Package expr は、シナリオの中で値を表す式を扱う。
//
// 式はリテラルの JSON か、`$` で始まるキー 1 つのオブジェクト(参照・演算)で書く。
// 評価は副作用がなく決定的なので、再開時に評価し直しても同じ値になる。
// 値は書き換えず、ステップの出力と名前を参照で受け渡すので、データの流れは参照を辿るだけで分かる。
//
// 値は encoding/json が any に読んだ形(float64, string, bool, nil, []any, map[string]any)に揃える。
package expr

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/diag"
)

// NamePattern はステップ ID・引数・要素の名前の形。
const NamePattern = `[A-Za-z_][A-Za-z0-9_]*`

var (
	nameRe = regexp.MustCompile(`^` + NamePattern + `$`)
	refRe  = regexp.MustCompile(`^` + NamePattern + `(\.[^.$]+)*$`)
)

// IsName は s が名前として使えるか。
func IsName(s string) bool { return nameRe.MatchString(s) }

// Scope は名前から値を引く表。引数・要素名・ステップの出力が入る。
type Scope map[string]any

// With は s に name を足した新しい表を返す。s は書き換えない。
func (s Scope) With(name string, value any) Scope {
	next := s.Clone()
	next[name] = value
	return next
}

// Clone は s の浅い写しを返す。
func (s Scope) Clone() Scope {
	if s == nil {
		return Scope{}
	}
	return maps.Clone(s)
}

// Expr は読み込み済みの式。
type Expr interface {
	// Eval は式を評価する。
	Eval(Scope) (any, error)
	// children は中の式。参照の収集に使う。
	children() []Expr
}

// Secret は保管庫の秘密情報の名前。シナリオに `{"$secret": 名前}` と書いた場所でだけ現れ、
// データから作られることはない。値は操作が入力先のオリジンを示して引く。
type Secret struct{ Name string }

// MarshalJSON は書いたときと同じ `{"$secret": 名前}` にする。値は含めない。
func (s Secret) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"$secret": s.Name})
}

// Literal はそのまま使う JSON のスカラー。
type Literal struct{ Value any }

// Array は要素が式の配列。
type Array []Expr

// Object はキーが演算子でない、値が式のオブジェクト。
type Object map[string]Expr

// Ref は名前の値と、その中を辿るパス。
type Ref struct {
	Name string
	Path []string
}

// SecretRef は `{"$secret": 名前}`。評価すると Secret になる。
type SecretRef struct{ Name string }

// Operation は演算子の呼び出し。
type Operation struct {
	Op   string
	Args []Expr
	def  *operator
}

func (Literal) children() []Expr     { return nil }
func (a Array) children() []Expr     { return a }
func (Ref) children() []Expr         { return nil }
func (SecretRef) children() []Expr   { return nil }
func (o Operation) children() []Expr { return o.Args }
func (o Object) children() []Expr    { return slices.Collect(maps.Values(o)) }

func (l Literal) Eval(Scope) (any, error) { return l.Value, nil }

func (a Array) Eval(s Scope) (any, error) {
	out := make([]any, len(a))
	for i, e := range a {
		v, err := e.Eval(s)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (o Object) Eval(s Scope) (any, error) {
	out := make(map[string]any, len(o))
	for k, e := range o {
		v, err := e.Eval(s)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (r SecretRef) Eval(Scope) (any, error) { return Secret{Name: r.Name}, nil }

func (o Operation) Eval(s Scope) (any, error) {
	if o.def.lazy != nil {
		return o.def.lazy(o.Args, s)
	}
	args := make([]any, len(o.Args))
	for i, e := range o.Args {
		v, err := e.Eval(s)
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	return o.def.eval(args)
}

// Unavailable は、ステップを動かさなかったので出力がないこと。参照するとエラーになる。
type Unavailable struct{ Reason string }

func (r Ref) Eval(s Scope) (any, error) {
	value, ok := s[r.Name]
	if !ok {
		return nil, errorf("未定義の参照です: %s", r)
	}
	if u, ok := value.(Unavailable); ok {
		return nil, errorf("%s の出力はありません: %s", r.Name, u.Reason)
	}
	for i, key := range r.Path {
		next, ok := child(value, key)
		if !ok {
			at := Ref{Name: r.Name, Path: r.Path[:i]}
			return nil, errorf("%s に %s がありません: %s", at, key, r)
		}
		value = next
	}
	return value, nil
}

func (r Ref) String() string {
	return strings.Join(append([]string{r.Name}, r.Path...), ".")
}

// Refs は式が読む名前。実行せずに分かる。
func Refs(e Expr) []string {
	var names []string
	walk(e, func(e Expr) {
		if r, ok := e.(Ref); ok {
			names = append(names, r.Name)
		}
	})
	return names
}

// Secrets は式が使う秘密情報の名前。
func Secrets(e Expr) []string {
	var names []string
	walk(e, func(e Expr) {
		if r, ok := e.(SecretRef); ok {
			names = append(names, r.Name)
		}
	})
	return names
}

func walk(e Expr, f func(Expr)) {
	if e == nil {
		return
	}
	f(e)
	for _, c := range e.children() {
		walk(c, f)
	}
}

// Options は読み込みの決まり。
type Options struct {
	// Secret なら、式そのものとして `{"$secret": 名前}` を書ける。式の中には書けない。
	Secret bool
}

const plainKeyMessage = "`$` で始まるキーは演算子だけ。JSON Schema の $ref・$defs も使えないので展開して書く。$secret は秘密情報を書ける引数の値にだけ書ける"

// Parse は JSON の値 v を式として読む。path は v の位置で、誤りの位置に使う。
func Parse(v any, path string, opts Options) (Expr, diag.List) {
	var errs diag.List
	e := parse(v, path, opts, &errs)
	return e, errs
}

func parse(v any, path string, opts Options, errs *diag.List) Expr {
	switch v := v.(type) {
	case []any:
		out := make(Array, len(v))
		for i, item := range v {
			out[i] = parse(item, diag.Pointer(path, i), Options{}, errs)
		}
		return out
	case map[string]any:
		if len(v) == 1 {
			for key, arg := range v {
				if strings.HasPrefix(key, "$") {
					return parseOperator(key, arg, diag.Pointer(path, key), opts, errs)
				}
			}
		}
		out := make(Object, len(v))
		for key, item := range v {
			p := diag.Pointer(path, key)
			if strings.HasPrefix(key, "$") {
				errs.Add(p, plainKeyMessage)
				continue
			}
			out[key] = parse(item, p, Options{}, errs)
		}
		return out
	default:
		return Literal{Value: v}
	}
}

func parseOperator(key string, arg any, path string, opts Options, errs *diag.List) Expr {
	switch key {
	case "$ref":
		s, ok := arg.(string)
		if !ok || !refRe.MatchString(s) {
			errs.Add(path, "`名前.プロパティ.0` の形の文字列")
			return Literal{}
		}
		parts := strings.Split(s, ".")
		return Ref{Name: parts[0], Path: parts[1:]}
	case "$secret":
		s, ok := arg.(string)
		if !opts.Secret {
			errs.Add(path, plainKeyMessage)
		} else if !ok || s == "" {
			errs.Add(path, "秘密情報の名前の文字列")
		}
		return SecretRef{Name: s}
	}
	def, ok := operators[key]
	if !ok {
		errs.Add(path, "未知の演算子です: %s", key)
		return Literal{}
	}
	op := Operation{Op: key, def: def}
	if def.arity == unary {
		op.Args = []Expr{parse(arg, path, Options{}, errs)}
		return op
	}
	items, ok := arg.([]any)
	if !ok {
		errs.Add(path, "引数の配列")
		return op
	}
	if def.arity != variadic && len(items) != def.arity {
		errs.Add(path, "引数は %d 個", def.arity)
		return op
	}
	op.Args = make([]Expr, len(items))
	for i, item := range items {
		op.Args[i] = parse(item, diag.Pointer(path, i), Options{}, errs)
	}
	return op
}

// CheckPlain は v が `$` で始まるキーを持たない JSON かを確かめる。
func CheckPlain(v any, path string) diag.List {
	var errs diag.List
	var check func(v any, path string)
	check = func(v any, path string) {
		switch v := v.(type) {
		case []any:
			for i, item := range v {
				check(item, diag.Pointer(path, i))
			}
		case map[string]any:
			for key, item := range v {
				p := diag.Pointer(path, key)
				if strings.HasPrefix(key, "$") {
					errs.Add(p, plainKeyMessage)
				}
				check(item, p)
			}
		}
	}
	check(v, path)
	return errs
}

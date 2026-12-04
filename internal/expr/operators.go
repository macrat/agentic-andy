package expr

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

const (
	unary    = 0
	variadic = -1
)

type operator struct {
	// arity は引数の数。unary は式 1 つ、variadic は任意の長さの配列、それ以外はその長さの配列。
	arity       int
	description string
	eval        func(args []any) (any, error)
	// lazy は必要な分だけ引数を評価する演算子の実装。
	lazy func(args []Expr, s Scope) (any, error)
}

var operators map[string]*operator

func init() {
	operators = map[string]*operator{
		"$eq": {arity: 2, description: "[a, b] が等しい(配列やオブジェクトは中身で比べる)",
			eval: func(a []any) (any, error) { return reflect.DeepEqual(a[0], a[1]), nil }},
		"$ne": {arity: 2, description: "[a, b] が等しくない",
			eval: func(a []any) (any, error) { return !reflect.DeepEqual(a[0], a[1]), nil }},
		"$lt": {arity: 2, description: "[a, b] で a < b。数どうしか文字列どうし",
			eval: compare(func(c int) bool { return c < 0 })},
		"$lte": {arity: 2, description: "[a, b] で a <= b",
			eval: compare(func(c int) bool { return c <= 0 })},
		"$gt": {arity: 2, description: "[a, b] で a > b",
			eval: compare(func(c int) bool { return c > 0 })},
		"$gte": {arity: 2, description: "[a, b] で a >= b",
			eval: compare(func(c int) bool { return c >= 0 })},
		"$and": {arity: variadic, description: "すべて true。false が出たら残りは評価しない",
			lazy: func(args []Expr, s Scope) (any, error) { return shortCircuit(args, s, false) }},
		"$or": {arity: variadic, description: "どれかが true。true が出たら残りは評価しない",
			lazy: func(args []Expr, s Scope) (any, error) { return shortCircuit(args, s, true) }},
		"$not": {arity: unary, description: "true と false を逆にする",
			eval: func(a []any) (any, error) {
				b, err := Bool(a[0])
				return !b, err
			}},
		"$if": {arity: 3, description: "[条件, true のときの値, false のときの値]。選ばなかった方は評価しない",
			lazy: func(args []Expr, s Scope) (any, error) {
				c, err := args[0].Eval(s)
				if err != nil {
					return nil, err
				}
				b, err := Bool(c)
				if err != nil {
					return nil, err
				}
				if b {
					return args[1].Eval(s)
				}
				return args[2].Eval(s)
			}},
		"$add": {arity: variadic, description: "数の和",
			eval: func(a []any) (any, error) {
				sum := 0.0
				for _, x := range a {
					n, err := number(x)
					if err != nil {
						return nil, err
					}
					sum += n
				}
				return sum, nil
			}},
		"$concat": {arity: variadic, description: "文字列をつなぐ。文字列以外は JSON にする",
			eval: func(a []any) (any, error) {
				var b strings.Builder
				for _, x := range a {
					b.WriteString(Text(x))
				}
				return b.String(), nil
			}},
		"$join": {arity: 2, description: "[配列, 区切り] をつないだ文字列。文字列以外の要素は JSON にする",
			eval: func(a []any) (any, error) {
				items, err := array(a[0])
				if err != nil {
					return nil, err
				}
				parts := make([]string, len(items))
				for i, x := range items {
					parts[i] = Text(x)
				}
				return strings.Join(parts, Text(a[1])), nil
			}},
		"$flatten": {arity: variadic, description: "配列をつないで 1 つの配列にする",
			eval: func(a []any) (any, error) {
				out := []any{}
				for _, x := range a {
					items, err := array(x)
					if err != nil {
						return nil, err
					}
					out = append(out, items...)
				}
				return out, nil
			}},
		"$len": {arity: unary, description: "文字列(文字数)か配列の長さ",
			eval: func(a []any) (any, error) {
				switch x := a[0].(type) {
				case string:
					return float64(len([]rune(x))), nil
				case []any:
					return float64(len(x)), nil
				}
				return nil, errorf("文字列か配列ではありません: %s", show(a[0]))
			}},
		"$at": {arity: 2, description: "[配列, 添字] の要素。範囲外は null",
			eval: func(a []any) (any, error) {
				items, err := array(a[0])
				if err != nil {
					return nil, err
				}
				i, err := index(a[1])
				if err != nil {
					return nil, err
				}
				if i < 0 || i >= len(items) {
					return nil, nil
				}
				return items[i], nil
			}},
		"$urlencode": {arity: unary, description: "URL の部品として文字列をエスケープする(JavaScript の encodeURIComponent と同じ)",
			eval: func(a []any) (any, error) { return encodeURIComponent(Text(a[0])), nil }},
	}
}

// OperatorDoc は演算子の説明。JSON Schema の生成に使う。
type OperatorDoc struct {
	Name        string
	Description string
	// Arity は引数の数。0 なら式 1 つ、-1 なら任意の長さの配列。
	Arity int
}

// Operators は演算子の一覧を名前の順に返す。
func Operators() []OperatorDoc {
	docs := make([]OperatorDoc, 0, len(operators))
	for name, op := range operators {
		docs = append(docs, OperatorDoc{Name: name, Description: op.description, Arity: op.arity})
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].Name < docs[j].Name })
	return docs
}

func shortCircuit(args []Expr, s Scope, stop bool) (any, error) {
	for _, e := range args {
		v, err := e.Eval(s)
		if err != nil {
			return nil, err
		}
		b, err := Bool(v)
		if err != nil {
			return nil, err
		}
		if b == stop {
			return stop, nil
		}
	}
	return !stop, nil
}

func compare(ok func(int) bool) func([]any) (any, error) {
	return func(a []any) (any, error) {
		switch x := a[0].(type) {
		case float64:
			if y, same := a[1].(float64); same {
				return ok(cmpFloat(x, y)), nil
			}
		case string:
			if y, same := a[1].(string); same {
				return ok(strings.Compare(x, y)), nil
			}
		}
		return nil, errorf("比べられません: %s と %s", show(a[0]), show(a[1]))
	}
}

func cmpFloat(x, y float64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// Bool は v が true か false ならその値を返す。
func Bool(v any) (bool, error) {
	if b, ok := v.(bool); ok {
		return b, nil
	}
	return false, errorf("true か false ではありません: %s", show(v))
}

func array(v any) ([]any, error) {
	if a, ok := v.([]any); ok {
		return a, nil
	}
	return nil, errorf("配列ではありません: %s", show(v))
}

func number(v any) (float64, error) {
	if n, ok := v.(float64); ok {
		return n, nil
	}
	return 0, errorf("数ではありません: %s", show(v))
}

func index(v any) (int, error) {
	n, err := number(v)
	if err != nil {
		return 0, err
	}
	if n != math.Trunc(n) {
		return 0, errorf("整数ではありません: %s", show(v))
	}
	return int(n), nil
}

// child はオブジェクトのプロパティか、配列の添字の要素を返す。
func child(value any, key string) (any, bool) {
	switch v := value.(type) {
	case map[string]any:
		c, ok := v[key]
		return c, ok
	case []any:
		var i int
		if _, err := fmt.Sscanf(key, "%d", &i); err != nil || fmt.Sprint(i) != key || i < 0 || i >= len(v) {
			return nil, false
		}
		return v[i], true
	}
	return nil, false
}

// Text は文字列ならそのまま、それ以外は JSON にする。
func Text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return show(v)
}

func show(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func encodeURIComponent(s string) string {
	const unreserved = "-_.!~*'()"
	var b strings.Builder
	for _, c := range []byte(s) {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte(unreserved, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Error は式の評価の誤り。
type Error struct{ msg string }

func (e *Error) Error() string { return e.msg }

func errorf(format string, args ...any) error {
	return &Error{msg: fmt.Sprintf(format, args...)}
}

// IsError は err が式の評価の誤りか。
func IsError(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

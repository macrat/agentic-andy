package scenario

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// Expr はコンパイル済みの jq の式。入力(.)は null で、値は変数 $名前 から読む。
type Expr struct {
	Src  string
	ast  *gojq.Query
	code *gojq.Code
	vars []string
	// Refs は式が参照するシナリオの変数の名前。
	Refs []string
}

// exprTimeout は 1 つの式を評価できる時間の上限。無限ループで実行が固まるのを防ぐ。
const exprTimeout = 5 * time.Second

// CompileExpr は式をコンパイルする。vars は式から見える変数の名前。
func CompileExpr(src string, vars []string) (*Expr, error) {
	if strings.TrimSpace(src) == "" {
		return nil, errors.New("式が空です")
	}
	q, err := gojq.Parse(src)
	if err != nil {
		return nil, fmt.Errorf("式 %q を読めません: %w", src, err)
	}
	if len(q.Imports) > 0 {
		return nil, fmt.Errorf("式 %q: import と include は使えません", src)
	}
	vars = sortedSet(vars)
	names := make([]string, len(vars))
	for i, v := range vars {
		names[i] = "$" + v
	}
	code, err := gojq.Compile(q, gojq.WithVariables(names))
	if err != nil {
		return nil, fmt.Errorf("式 %q: %w", src, err)
	}
	refs := map[string]bool{}
	walkQuery(q, func(t *gojq.Term) {
		if t.Type == gojq.TermTypeFunc && strings.HasPrefix(t.Func.Name, "$") {
			name := t.Func.Name[1:]
			if slices.Contains(vars, name) {
				refs[name] = true
			}
		}
		if t.Object != nil {
			for _, kv := range t.Object.KeyVals {
				// {$x} と {$x: v} は、どちらも変数 $x を使う。{"$x": v} は KeyString なので Key は空。
				if strings.HasPrefix(kv.Key, "$") && slices.Contains(vars, kv.Key[1:]) {
					refs[kv.Key[1:]] = true
				}
			}
		}
	})
	return &Expr{Src: src, ast: q, code: code, vars: vars, Refs: sortedKeys(refs)}, nil
}

// Eval は式を評価する。式はちょうど 1 つの値を返さなければならない。
func (e *Expr) Eval(ctx context.Context, env map[string]any) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, exprTimeout)
	defer cancel()
	values := make([]any, len(e.vars))
	for i, v := range e.vars {
		values[i] = env[v]
	}
	iter := e.code.RunWithContext(ctx, nil, values...)
	var out []any
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if err, ok := v.(error); ok {
			var halt *gojq.HaltError
			if errors.As(err, &halt) && halt.Value() == nil {
				break
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("式 %q の評価が %s を超えました", e.Src, exprTimeout)
			}
			return nil, fmt.Errorf("式 %q: %w", e.Src, err)
		}
		out = append(out, normalizeJQ(v))
		if len(out) > 1 {
			return nil, fmt.Errorf("式 %q が複数の値を返しました。配列にするなら [ ] で囲んでください", e.Src)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("式 %q が値を返しませんでした", e.Src)
	}
	return out[0], nil
}

// normalizeJQ は gojq の整数を float64 にそろえ、値の表し方を JSON を読んだときと同じにする。
func normalizeJQ(v any) any {
	switch v := v.(type) {
	case int:
		return float64(v)
	case []any:
		for i := range v {
			v[i] = normalizeJQ(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = normalizeJQ(v[k])
		}
	}
	return v
}

func walkQuery(q *gojq.Query, fn func(*gojq.Term)) {
	if q == nil {
		return
	}
	for _, fd := range q.FuncDefs {
		walkQuery(fd.Body, fn)
	}
	walkTerm(q.Term, fn)
	walkQuery(q.Left, fn)
	walkQuery(q.Right, fn)
	walkPatterns(q.Patterns, fn)
}

// walkPatterns は、分解して束ねる形(. as {($k): $v} など)の中の式をたどる。
func walkPatterns(ps []*gojq.Pattern, fn func(*gojq.Term)) {
	for _, p := range ps {
		walkPatterns(p.Array, fn)
		for _, o := range p.Object {
			walkQuery(o.KeyQuery, fn)
			walkString(o.KeyString, fn)
			if o.Val != nil {
				walkPatterns([]*gojq.Pattern{o.Val}, fn)
			}
		}
	}
}

func walkTerm(t *gojq.Term, fn func(*gojq.Term)) {
	if t == nil {
		return
	}
	fn(t)
	if t.Index != nil {
		walkIndex(t.Index, fn)
	}
	if t.Func != nil {
		for _, a := range t.Func.Args {
			walkQuery(a, fn)
		}
	}
	if t.Object != nil {
		for _, kv := range t.Object.KeyVals {
			walkQuery(kv.KeyQuery, fn)
			walkString(kv.KeyString, fn)
			walkQuery(kv.Val, fn)
		}
	}
	if t.Array != nil {
		walkQuery(t.Array.Query, fn)
	}
	if t.Unary != nil {
		walkTerm(t.Unary.Term, fn)
	}
	walkString(t.Str, fn)
	if t.If != nil {
		walkQuery(t.If.Cond, fn)
		walkQuery(t.If.Then, fn)
		for _, e := range t.If.Elif {
			walkQuery(e.Cond, fn)
			walkQuery(e.Then, fn)
		}
		walkQuery(t.If.Else, fn)
	}
	if t.Try != nil {
		walkQuery(t.Try.Body, fn)
		walkQuery(t.Try.Catch, fn)
	}
	if t.Reduce != nil {
		walkQuery(t.Reduce.Query, fn)
		walkPatterns(t.Reduce.Patterns, fn)
		walkQuery(t.Reduce.Start, fn)
		walkQuery(t.Reduce.Update, fn)
	}
	if t.Foreach != nil {
		walkQuery(t.Foreach.Query, fn)
		walkPatterns(t.Foreach.Patterns, fn)
		walkQuery(t.Foreach.Start, fn)
		walkQuery(t.Foreach.Update, fn)
		walkQuery(t.Foreach.Extract, fn)
	}
	if t.Label != nil {
		walkQuery(t.Label.Body, fn)
	}
	walkQuery(t.Query, fn)
	for _, s := range t.SuffixList {
		if s.Index != nil {
			walkIndex(s.Index, fn)
		}
	}
}

func walkIndex(i *gojq.Index, fn func(*gojq.Term)) {
	walkString(i.Str, fn)
	walkQuery(i.Start, fn)
	walkQuery(i.End, fn)
}

func walkString(s *gojq.String, fn func(*gojq.Term)) {
	if s == nil {
		return
	}
	for _, q := range s.Queries {
		walkQuery(q, fn)
	}
}

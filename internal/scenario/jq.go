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
				if kv.Val == nil && strings.HasPrefix(kv.Key, "$") && slices.Contains(vars, kv.Key[1:]) {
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

// Infer は式の結果の型を推論する。分からない部分は不定にする。
func (e *Expr) Infer(env map[string]*Type) *Type {
	in := &inferer{env: env}
	t := in.query(e.ast, TNull)
	if t == nil {
		return TUnknown
	}
	return t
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
		walkQuery(t.Reduce.Start, fn)
		walkQuery(t.Reduce.Update, fn)
	}
	if t.Foreach != nil {
		walkQuery(t.Foreach.Query, fn)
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

type inferer struct {
	env   map[string]*Type
	depth int
}

var never = &Type{}

func (in *inferer) with(name string, t *Type) *inferer {
	env := make(map[string]*Type, len(in.env)+1)
	for k, v := range in.env {
		env[k] = v
	}
	env[name] = t
	return &inferer{env: env, depth: in.depth}
}

func (in *inferer) query(q *gojq.Query, input *Type) *Type {
	if q == nil {
		return input
	}
	in.depth++
	defer func() { in.depth-- }()
	if in.depth > 64 || len(q.FuncDefs) > 0 {
		return TUnknown
	}
	if q.Term != nil {
		return in.term(q.Term, input)
	}
	switch q.Op {
	case gojq.OpPipe:
		left := in.query(q.Left, input)
		if len(q.Patterns) > 0 {
			next := in
			for _, p := range q.Patterns {
				if p.Name != "" {
					next = next.with(strings.TrimPrefix(p.Name, "$"), left)
				} else {
					next = next.bindUnknown(p)
				}
			}
			return next.query(q.Right, input)
		}
		return in.query(q.Right, left)
	case gojq.OpComma:
		return Union(in.query(q.Left, input), in.query(q.Right, input))
	case gojq.OpEq, gojq.OpNe, gojq.OpGt, gojq.OpLt, gojq.OpGe, gojq.OpLe, gojq.OpAnd, gojq.OpOr:
		return TBool
	case gojq.OpAlt:
		l := in.query(q.Left, input)
		r := in.query(q.Right, input)
		if !l.Unknown {
			l = &Type{Kinds: l.Kinds &^ KNull, Elem: l.Elem, Fields: l.Fields, Rest: l.Rest}
		}
		return Union(l, r)
	case gojq.OpAdd, gojq.OpSub, gojq.OpMul, gojq.OpDiv, gojq.OpMod:
		return arith(q.Op, in.query(q.Left, input), in.query(q.Right, input))
	}
	return TUnknown
}

func (in *inferer) bindUnknown(p *gojq.Pattern) *inferer {
	next := in
	for _, a := range p.Array {
		next = next.bindUnknown(a)
	}
	for _, o := range p.Object {
		if strings.HasPrefix(o.Key, "$") {
			next = next.with(o.Key[1:], TUnknown)
		}
		if o.Val != nil {
			next = next.bindUnknown(o.Val)
		}
	}
	if p.Name != "" {
		next = next.with(strings.TrimPrefix(p.Name, "$"), TUnknown)
	}
	return next
}

func arith(op gojq.Operator, l, r *Type) *Type {
	if l.Unknown || r.Unknown {
		return TUnknown
	}
	nonNull := func(t *Type) *Type {
		return &Type{Kinds: t.Kinds &^ KNull, Elem: t.Elem, Fields: t.Fields, Rest: t.Rest}
	}
	switch op {
	case gojq.OpAdd:
		if l.Kinds == KNull {
			return r
		}
		if r.Kinds == KNull {
			return l
		}
		l, r = nonNull(l), nonNull(r)
		if l.Kinds == r.Kinds && (l.Kinds == KNumber || l.Kinds == KString || l.Kinds == KArray || l.Kinds == KObject) {
			return Union(l, r)
		}
	case gojq.OpSub:
		if l.Only(KNumber) && r.Only(KNumber) {
			return TNumber
		}
		if l.Only(KArray) && r.Only(KArray) {
			return l
		}
	case gojq.OpMul:
		if l.Only(KNumber) && r.Only(KNumber) {
			return TNumber
		}
		if l.Only(KString) && r.Only(KNumber) || l.Only(KNumber) && r.Only(KString) {
			return Union(TString, TNull)
		}
		if l.Only(KObject) && r.Only(KObject) {
			return TMap(TUnknown)
		}
	case gojq.OpDiv:
		if l.Only(KNumber) && r.Only(KNumber) {
			return TNumber
		}
		if l.Only(KString) && r.Only(KString) {
			return TArray(TString)
		}
	case gojq.OpMod:
		if l.Only(KNumber) && r.Only(KNumber) {
			return TNumber
		}
	}
	return TUnknown
}

func (in *inferer) term(t *gojq.Term, input *Type) *Type {
	r := in.termBase(t, input)
	for _, s := range t.SuffixList {
		switch {
		case s.Iter:
			r = r.Iter()
		case s.Index != nil:
			r = in.index(s.Index, r)
		}
	}
	return r
}

func (in *inferer) index(i *gojq.Index, input *Type) *Type {
	switch {
	case i.Name != "":
		return input.Field(i.Name)
	case i.Str != nil && len(i.Str.Queries) == 0:
		return input.Field(i.Str.Str)
	case i.IsSlice:
		return input
	case i.Start != nil:
		k := in.query(i.Start, TNull)
		if k.Only(KNumber) {
			return input.Index()
		}
		if k.Only(KString) && !input.Unknown && input.Kinds&KObject != 0 {
			return Union(input.valueType(), TNull)
		}
	}
	return TUnknown
}

func (in *inferer) termBase(t *gojq.Term, input *Type) *Type {
	switch t.Type {
	case gojq.TermTypeIdentity:
		return input
	case gojq.TermTypeNull:
		return TNull
	case gojq.TermTypeTrue, gojq.TermTypeFalse:
		return TBool
	case gojq.TermTypeNumber:
		return TNumber
	case gojq.TermTypeString, gojq.TermTypeFormat:
		return TString
	case gojq.TermTypeIndex:
		return in.index(t.Index, input)
	case gojq.TermTypeFunc:
		return in.fn(t.Func, input)
	case gojq.TermTypeObject:
		return in.object(t.Object, input)
	case gojq.TermTypeArray:
		if t.Array.Query == nil {
			return TArray(nil)
		}
		e := in.query(t.Array.Query, input)
		if !e.Unknown && e.Kinds == 0 {
			return TArray(nil)
		}
		return TArray(e)
	case gojq.TermTypeUnary:
		return TNumber
	case gojq.TermTypeIf:
		r := in.query(t.If.Then, input)
		for _, e := range t.If.Elif {
			r = Union(r, in.query(e.Then, input))
		}
		return Union(r, in.query(t.If.Else, input))
	case gojq.TermTypeTry:
		r := in.query(t.Try.Body, input)
		if t.Try.Catch != nil {
			r = Union(r, in.query(t.Try.Catch, TString))
		}
		return r
	case gojq.TermTypeReduce:
		start := in.query(t.Reduce.Start, input)
		next := in
		for _, p := range t.Reduce.Patterns {
			next = next.bindUnknown(p)
		}
		return Union(start, next.query(t.Reduce.Update, start))
	case gojq.TermTypeLabel:
		return in.query(t.Label.Body, input)
	case gojq.TermTypeBreak:
		return never
	case gojq.TermTypeQuery:
		return in.query(t.Query, input)
	}
	return TUnknown
}

func (in *inferer) object(o *gojq.Object, input *Type) *Type {
	fields := map[string]*Type{}
	var rest *Type
	dynamic := false
	for _, kv := range o.KeyVals {
		key := kv.Key
		switch {
		case kv.KeyString != nil && len(kv.KeyString.Queries) == 0:
			key = kv.KeyString.Str
		case kv.KeyString != nil || kv.KeyQuery != nil:
			dynamic = true
		}
		var vt *Type
		switch {
		case kv.Val != nil:
			vt = in.query(kv.Val, input)
		case strings.HasPrefix(key, "$"):
			vt = in.fn(&gojq.Func{Name: key}, input)
			key = key[1:]
		default:
			vt = input.Field(key)
		}
		if dynamic {
			rest = Union(rest, vt)
			continue
		}
		fields[key] = vt
	}
	if dynamic {
		for _, k := range sortedKeys(fields) {
			rest = Union(rest, fields[k])
		}
		return TMap(rest)
	}
	return TObject(fields)
}

func (in *inferer) arg(f *gojq.Func, i int, input *Type) *Type {
	if i >= len(f.Args) {
		return TUnknown
	}
	return in.query(f.Args[i], input)
}

func (in *inferer) fn(f *gojq.Func, input *Type) *Type {
	if strings.HasPrefix(f.Name, "$") {
		if t, ok := in.env[f.Name[1:]]; ok && t != nil {
			return t
		}
		return TUnknown
	}
	switch f.Name {
	case "empty", "error", "halt", "halt_error", "input", "inputs":
		return never
	case "not", "test", "startswith", "endswith", "contains", "inside", "has", "in",
		"any", "all", "isempty", "isnan", "isinfinite", "isnormal", "isvalid":
		return TBool
	case "length", "utf8bytelength", "tonumber", "floor", "ceil", "round", "sqrt", "fabs",
		"pow", "log", "log10", "log2", "exp", "exp10", "now", "fromdate", "mktime",
		"fromdateiso8601", "infinite", "nan", "abs", "trunc", "significand":
		return TNumber
	case "tostring", "tojson", "type", "ascii_downcase", "ascii_upcase", "ltrimstr", "rtrimstr",
		"trim", "ltrim", "rtrim", "join", "sub", "gsub", "todate", "strftime", "strflocaltime",
		"todateiso8601", "implode", "ascii", "@text", "@json", "@html", "@uri", "@csv", "@tsv",
		"@sh", "@base64", "@base64d":
		return TString
	case "keys", "keys_unsorted", "split", "builtins":
		return TArray(TString)
	case "splits":
		return TString
	case "explode", "indices":
		return TArray(TNumber)
	case "index", "rindex":
		return Union(TNumber, TNull)
	case "range":
		return TNumber
	case "map":
		return TArray(in.arg(f, 0, input.Iter()))
	case "map_values":
		return input
	case "select", "values", "sort", "unique", "reverse", "sort_by", "unique_by",
		"del", "delpaths":
		return input
	case "group_by":
		return TArray(input)
	case "add":
		if len(f.Args) == 1 {
			return Union(in.arg(f, 0, input).Iter(), TNull)
		}
		return Union(input.Iter(), TNull)
	case "first", "last", "min", "max", "min_by", "max_by":
		if len(f.Args) == 1 && (f.Name == "first" || f.Name == "last") {
			return in.arg(f, 0, input)
		}
		return Union(input.Iter(), TNull)
	case "nth":
		return Union(input.Iter(), TNull)
	case "limit", "until", "while", "repeat":
		return in.arg(f, len(f.Args)-1, input)
	case "to_entries":
		return TArray(TObject(map[string]*Type{"key": TString, "value": input.valueType()}))
	case "from_entries", "with_entries":
		return TMap(TUnknown)
	case "flatten":
		return TArray(TUnknown)
	case "match":
		return TMap(TUnknown)
	case "capture":
		return TMap(Union(TString, TNull))
	case "tostream", "fromstream", "fromjson", "getpath", "paths", "leaf_paths", "env",
		"input_line_number", "recurse", "walk", "debug", "stderr":
		return TUnknown
	case "null":
		return TNull
	case "true", "false":
		return TBool
	}
	return TUnknown
}

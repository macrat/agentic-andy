package scenario

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	"github.com/itchyny/gojq"
)

// Infer は式の結果の型を推論する。env は変数の型。
// 型はユニオン型で表し、推論しきれない部分だけを不定にする。
func (e *Expr) Infer(env map[string]*Type) *Type {
	in := &inferer{vars: env, st: &inferState{calls: map[string]*Type{}}}
	return in.query(e.ast, TNull)
}

// never は値を 1 つも返さない式(empty やエラー)の型。
var never = &Type{}

func isNever(t *Type) bool { return t == nil || !t.Unknown && t.Kinds == 0 }

const (
	// maxInferSteps と maxInferDepth は推論にかける手間の上限。超えた部分は不定にする。
	maxInferSteps = 200000
	maxInferDepth = 256
	// maxFixpoint は再帰・reduce・foreach の型が収束するまで繰り返す回数の上限。
	maxFixpoint = 16
)

type inferState struct {
	steps, depth int
	// calls は評価中の関数呼び出しについて、いま仮定している結果の型。再帰呼び出しはこの型を返す。
	calls map[string]*Type
	// errs は評価中の try ごとに、error で投げうる値の型。
	errs []*Type
}

// closure は呼び出せる関数。利用者が定義した関数(def)、フィルタの引数(body)、値の引数(typ)のいずれか。
type closure struct {
	def  *gojq.FuncDef
	body *gojq.Query
	typ  *Type
	env  *inferer
}

type inferer struct {
	vars  map[string]*Type
	funcs map[string]*closure
	st    *inferState
}

func (in *inferer) withVar(name string, t *Type) *inferer {
	vars := maps.Clone(in.vars)
	if vars == nil {
		vars = map[string]*Type{}
	}
	vars[name] = t
	return &inferer{vars: vars, funcs: in.funcs, st: in.st}
}

func (in *inferer) withFunc(key string, c *closure) *inferer {
	funcs := maps.Clone(in.funcs)
	if funcs == nil {
		funcs = map[string]*closure{}
	}
	funcs[key] = c
	return &inferer{vars: in.vars, funcs: funcs, st: in.st}
}

func funcKey(name string, arity int) string { return name + "/" + strconv.Itoa(arity) }

func (in *inferer) define(fd *gojq.FuncDef) *inferer {
	c := &closure{def: fd}
	next := in.withFunc(funcKey(fd.Name, len(fd.Args)), c)
	c.env = next
	return next
}

// enter は推論の手間を数え、上限を超えたら偽を返す。
func (in *inferer) enter() bool {
	in.st.steps++
	in.st.depth++
	return in.st.steps <= maxInferSteps && in.st.depth <= maxInferDepth
}

func (in *inferer) leave() { in.st.depth-- }

func (in *inferer) query(q *gojq.Query, input *Type) *Type {
	if q == nil || isNever(input) {
		return input
	}
	defer in.leave()
	if !in.enter() {
		return TUnknown
	}
	for _, fd := range q.FuncDefs {
		in = in.define(fd)
	}
	if q.Term != nil {
		return in.term(q.Term, input)
	}
	switch q.Op {
	case gojq.OpPipe:
		if len(q.Patterns) > 0 {
			return in.bindPatterns(q.Patterns, in.query(q.Left, input)).query(q.Right, input)
		}
		return in.query(q.Right, in.query(q.Left, input))
	case gojq.OpComma:
		return Union(in.query(q.Left, input), in.query(q.Right, input))
	case gojq.OpEq, gojq.OpNe, gojq.OpGt, gojq.OpLt, gojq.OpGe, gojq.OpLe:
		if isNever(in.query(q.Left, input)) || isNever(in.query(q.Right, input)) {
			return never
		}
		return TBool
	case gojq.OpAnd, gojq.OpOr:
		if isNever(in.query(q.Left, input)) {
			return never
		}
		in.query(q.Right, input)
		return TBool
	case gojq.OpAlt:
		l := in.query(q.Left, input)
		return Union(without(l, KNull), in.query(q.Right, input))
	case gojq.OpAdd, gojq.OpSub, gojq.OpMul, gojq.OpDiv, gojq.OpMod:
		return arith(q.Op, in.query(q.Left, input), in.query(q.Right, input))
	case gojq.OpAssign, gojq.OpModify, gojq.OpUpdateAdd, gojq.OpUpdateSub, gojq.OpUpdateMul,
		gojq.OpUpdateDiv, gojq.OpUpdateMod, gojq.OpUpdateAlt:
		return in.assign(q, input)
	}
	return TUnknown
}

// bindPatterns は「式 as パターン」の変数を束縛する。?// で並べたパターンでは、
// あるパターンに現れない変数は null になる。
func (in *inferer) bindPatterns(ps []*gojq.Pattern, v *Type) *inferer {
	var all []map[string]*Type
	names := map[string]bool{}
	for _, p := range ps {
		m := map[string]*Type{}
		bindPattern(p, v, m)
		for k := range m {
			names[k] = true
		}
		all = append(all, m)
	}
	for _, name := range sortedKeys(names) {
		var t *Type
		for _, m := range all {
			if x, ok := m[name]; ok {
				t = Union(t, x)
			} else {
				t = Union(t, TNull)
			}
		}
		in = in.withVar(name, t)
	}
	return in
}

func bindPattern(p *gojq.Pattern, v *Type, m map[string]*Type) {
	if p.Name != "" {
		m[strings.TrimPrefix(p.Name, "$")] = v
	}
	for _, a := range p.Array {
		bindPattern(a, v.Index(), m)
	}
	for _, o := range p.Object {
		var ft *Type
		switch {
		case o.KeyString != nil && len(o.KeyString.Queries) == 0:
			ft = v.Field(o.KeyString.Str)
		case o.KeyString != nil || o.KeyQuery != nil:
			ft = anyField(v)
		case strings.HasPrefix(o.Key, "$"):
			ft = v.Field(o.Key[1:])
			m[o.Key[1:]] = ft
		default:
			ft = v.Field(o.Key)
		}
		if o.Val != nil {
			bindPattern(o.Val, ft, m)
		}
	}
}

func (in *inferer) term(t *gojq.Term, input *Type) *Type {
	r := in.termBase(t, input)
	for _, s := range t.SuffixList {
		switch {
		case s.Iter:
			r = r.Iter()
		case s.Index != nil:
			r = in.index(s.Index, r, input)
		}
	}
	return r
}

// index は v[i] の型。添字の式は root(項の入力)に対して評価する。
func (in *inferer) index(i *gojq.Index, v, root *Type) *Type {
	if key, ok := literalKey(i); ok {
		switch k := key.(type) {
		case string:
			return v.Field(k)
		case float64:
			return v.Index()
		}
	}
	switch {
	case i.Str != nil:
		in.str(i.Str, root)
		return anyField(v)
	case i.IsSlice:
		in.query(i.Start, root)
		in.query(i.End, root)
		return slice(v)
	}
	return in.indexByType(v, in.query(i.Start, root))
}

// indexByType は、型 k の添字で v を引いた結果の型。
func (in *inferer) indexByType(v, k *Type) *Type {
	if k.Unknown || v.Unknown {
		return TUnknown
	}
	var r *Type
	if k.Has(KString) {
		r = Union(r, anyField(v))
	}
	if k.Has(KNumber) {
		r = Union(r, v.Index())
	}
	if k.Has(KObject) {
		r = Union(r, slice(v))
	}
	if k.Has(KArray) && v.Has(KArray|KNull) {
		r = Union(r, Union(TArray(TNumber), TNull))
	}
	if k.Has(KNull) && v.Has(KNull) {
		r = Union(r, TNull)
	}
	if r == nil {
		return never
	}
	return r
}

// literalKey は添字が定数ならその値(文字列か数)を返す。
func literalKey(i *gojq.Index) (any, bool) {
	switch {
	case i.Name != "":
		return i.Name, true
	case i.Str != nil && len(i.Str.Queries) == 0:
		return i.Str.Str, true
	case !i.IsSlice && i.Start != nil:
		return literal(i.Start)
	}
	return nil, false
}

// literal は式が文字列か数の定数ならその値を返す。
func literal(q *gojq.Query) (any, bool) {
	if q == nil || q.Term == nil || len(q.FuncDefs) > 0 || len(q.Term.SuffixList) > 0 {
		return nil, false
	}
	t := q.Term
	switch t.Type {
	case gojq.TermTypeString:
		if t.Str != nil && len(t.Str.Queries) == 0 {
			return t.Str.Str, true
		}
	case gojq.TermTypeNumber:
		if f, err := strconv.ParseFloat(t.Number, 64); err == nil {
			return f, true
		}
	case gojq.TermTypeQuery:
		return literal(t.Query)
	}
	return nil, false
}

// literalPath は [“a”, 0] のような定数のパスを読む。
func literalPath(q *gojq.Query) ([]any, bool) {
	if q == nil || q.Term == nil || q.Term.Type != gojq.TermTypeArray || len(q.Term.SuffixList) > 0 {
		return nil, false
	}
	var out []any
	var walk func(*gojq.Query) bool
	walk = func(q *gojq.Query) bool {
		if q == nil {
			return true
		}
		if q.Term == nil && q.Op == gojq.OpComma {
			return walk(q.Left) && walk(q.Right)
		}
		v, ok := literal(q)
		out = append(out, v)
		return ok
	}
	return out, walk(q.Term.Array.Query)
}

// pathSteps は [式, 式, …] の形のパスについて、各要素の型を返す。
func (in *inferer) pathSteps(q *gojq.Query, input *Type) ([]*Type, bool) {
	if q == nil || q.Term == nil || q.Term.Type != gojq.TermTypeArray || len(q.Term.SuffixList) > 0 {
		return nil, false
	}
	var out []*Type
	var walk func(*gojq.Query)
	walk = func(q *gojq.Query) {
		if q == nil {
			return
		}
		if q.Term == nil && q.Op == gojq.OpComma {
			walk(q.Left)
			walk(q.Right)
			return
		}
		out = append(out, in.query(q, input))
	}
	walk(q.Term.Array.Query)
	return out, true
}

func (in *inferer) str(s *gojq.String, input *Type) {
	if s == nil {
		return
	}
	for _, q := range s.Queries {
		in.query(q, input)
	}
}

func (in *inferer) termBase(t *gojq.Term, input *Type) *Type {
	switch t.Type {
	case gojq.TermTypeIdentity:
		return input
	case gojq.TermTypeRecurse:
		return deep(input)
	case gojq.TermTypeNull:
		return TNull
	case gojq.TermTypeTrue, gojq.TermTypeFalse:
		return TBool
	case gojq.TermTypeNumber:
		return TNumber
	case gojq.TermTypeString, gojq.TermTypeFormat:
		in.str(t.Str, input)
		return TString
	case gojq.TermTypeIndex:
		return in.index(t.Index, input, input)
	case gojq.TermTypeFunc:
		return in.fn(t.Func, input)
	case gojq.TermTypeObject:
		return in.object(t.Object, input)
	case gojq.TermTypeArray:
		if t.Array.Query == nil {
			return TArray(nil)
		}
		return arrayOf(in.query(t.Array.Query, input))
	case gojq.TermTypeUnary:
		if isNever(in.term(t.Unary.Term, input)) {
			return never
		}
		return TNumber
	case gojq.TermTypeIf:
		var r *Type
		in.query(t.If.Cond, input)
		r = in.query(t.If.Then, input)
		for _, e := range t.If.Elif {
			in.query(e.Cond, input)
			r = Union(r, in.query(e.Then, input))
		}
		return Union(r, in.query(t.If.Else, input))
	case gojq.TermTypeTry:
		// catch に渡るのは、組み込み関数のエラーのメッセージ(文字列)か、error で投げた値。
		in.st.errs = append(in.st.errs, TString)
		r := in.query(t.Try.Body, input)
		e := in.st.errs[len(in.st.errs)-1]
		in.st.errs = in.st.errs[:len(in.st.errs)-1]
		if t.Try.Catch != nil {
			r = Union(r, in.query(t.Try.Catch, e))
		}
		return r
	case gojq.TermTypeReduce:
		r := t.Reduce
		env := in.bindPatterns(r.Patterns, in.query(r.Query, input))
		return fixpoint(in.query(r.Start, input), func(acc *Type) *Type { return env.query(r.Update, acc) })
	case gojq.TermTypeForeach:
		f := t.Foreach
		env := in.bindPatterns(f.Patterns, in.query(f.Query, input))
		state := fixpoint(in.query(f.Start, input), func(acc *Type) *Type { return env.query(f.Update, acc) })
		return env.query(f.Extract, env.query(f.Update, state))
	case gojq.TermTypeLabel:
		return in.query(t.Label.Body, input)
	case gojq.TermTypeBreak:
		return never
	case gojq.TermTypeQuery:
		return in.query(t.Query, input)
	}
	return TUnknown
}

// fixpoint は start に f を繰り返し適用した結果すべてのユニオン。収束しなければ不定。
func fixpoint(start *Type, f func(*Type) *Type) *Type {
	cur := start
	for range maxFixpoint {
		next := Union(cur, f(cur))
		if next.String() == cur.String() {
			return next
		}
		cur = next
	}
	return TUnknown
}

func (in *inferer) object(o *gojq.Object, input *Type) *Type {
	fields := map[string]*Type{}
	var rest *Type
	dynamic := false
	for _, kv := range o.KeyVals {
		key, known := kv.Key, true
		switch {
		case kv.KeyString != nil && len(kv.KeyString.Queries) == 0:
			key = kv.KeyString.Str
		case kv.KeyString != nil:
			in.str(kv.KeyString, input)
			known = false
		case kv.KeyQuery != nil:
			in.query(kv.KeyQuery, input)
			known = false
		}
		var vt *Type
		switch {
		case kv.Val != nil:
			vt = in.query(kv.Val, input)
		case known && strings.HasPrefix(key, "$"):
			vt = in.fn(&gojq.Func{Name: key}, input)
			key = key[1:]
		case known:
			vt = input.Field(key)
		default:
			vt = anyField(input)
		}
		if isNever(vt) {
			return never
		}
		if known {
			fields[key] = vt
		} else {
			dynamic = true
			rest = Union(rest, vt)
		}
	}
	if dynamic {
		for _, k := range sortedKeys(fields) {
			rest = Union(rest, fields[k])
		}
		return TMap(rest)
	}
	return TObject(fields)
}

func (in *inferer) fn(f *gojq.Func, input *Type) *Type {
	if strings.HasPrefix(f.Name, "$") {
		switch f.Name {
		case "$ENV":
			return TMap(TString)
		}
		if t, ok := in.vars[f.Name[1:]]; ok && t != nil {
			return t
		}
		return TUnknown
	}
	if c := in.funcs[funcKey(f.Name, len(f.Args))]; c != nil {
		return in.call(c, f, input)
	}
	return in.builtin(f, input)
}

// call は関数を呼んだ結果の型。再帰する関数は、結果の型が収束するまで評価し直す。
func (in *inferer) call(c *closure, f *gojq.Func, input *Type) *Type {
	switch {
	case c.typ != nil:
		return c.typ
	case c.body != nil:
		return c.env.query(c.body, input)
	}
	env, key := in.bindArgs(c, f, input)
	if t, ok := in.st.calls[key]; ok {
		return t
	}
	defer delete(in.st.calls, key)
	assumed := never
	for range maxFixpoint {
		in.st.calls[key] = assumed
		next := Union(assumed, env.query(c.def.Body, input))
		if next.String() == assumed.String() {
			return next
		}
		assumed = next
	}
	return TUnknown
}

// bindArgs は関数の引数を束縛した環境と、再帰を見分けるための呼び出しのキーを返す。
// 値の引数($x)は変数と、その値を返す関数 x の両方になる。
func (in *inferer) bindArgs(c *closure, f *gojq.Func, input *Type) (*inferer, string) {
	env := c.env
	var key strings.Builder
	fmt.Fprintf(&key, "%p:%s", c.def, input)
	for i, p := range c.def.Args {
		if strings.HasPrefix(p, "$") {
			v := in.query(f.Args[i], input)
			env = env.withVar(p[1:], v).withFunc(funcKey(p[1:], 0), &closure{typ: v})
			fmt.Fprintf(&key, ":%s", v)
		} else {
			env = env.withFunc(funcKey(p, 0), &closure{body: f.Args[i], env: in})
			fmt.Fprintf(&key, ":%p", f.Args[i])
		}
	}
	return env, key.String()
}

func (in *inferer) arg(f *gojq.Func, i int, input *Type) *Type {
	return in.query(f.Args[i], input)
}

var mathFuncs = map[string]bool{}

func init() {
	for _, n := range strings.Fields(`sin cos tan asin acos atan sinh cosh tanh asinh acosh atanh
		floor round nearbyint rint ceil trunc significand fabs sqrt cbrt exp exp10 exp2 expm1
		log log10 log1p log2 logb gamma tgamma lgamma erf erfc j0 j1 y0 y1 atan2 copysign drem
		fdim fmax fmin fmod hypot jn nextafter nexttoward remainder ldexp scalb scalbln yn pow fma`) {
		mathFuncs[n] = true
	}
}

var (
	tPath  = TArray(Union(TString, TNumber))
	tMatch = TObject(map[string]*Type{
		"offset": TNumber, "length": TNumber, "string": TString,
		"captures": TArray(TObject(map[string]*Type{
			"offset": TNumber, "length": TNumber,
			"string": Union(TString, TNull), "name": Union(TString, TNull),
		})),
	})
)

// builtin は jq の組み込み関数の結果の型。
func (in *inferer) builtin(f *gojq.Func, input *Type) *Type {
	n := len(f.Args)
	if mathFuncs[f.Name] {
		for i := range n {
			in.arg(f, i, input)
		}
		return TNumber
	}
	switch f.Name {
	case "error":
		if len(in.st.errs) > 0 {
			v := input
			if n == 1 {
				v = in.arg(f, 0, input)
			}
			in.st.errs[len(in.st.errs)-1] = Union(in.st.errs[len(in.st.errs)-1], v)
		}
		return never
	case "empty", "halt", "halt_error", "input", "inputs":
		return never
	case "not", "test", "startswith", "endswith", "contains", "inside", "has", "in",
		"any", "all", "isempty", "isnan", "isinfinite", "isfinite", "isnormal", "IN", "toboolean":
		return TBool
	case "length", "utf8bytelength", "tonumber", "now", "mktime", "fromdate", "fromdateiso8601",
		"infinite", "nan", "bsearch", "range":
		return TNumber
	case "tostring", "tojson", "type", "ascii_downcase", "ascii_upcase", "ltrim", "rtrim", "trim",
		"join", "sub", "gsub", "todate", "todateiso8601", "strftime", "strflocaltime", "implode",
		"format", "splits":
		return TString
	case "abs", "ltrimstr", "rtrimstr", "trimstr", "debug":
		return input
	case "null":
		return TNull
	case "true", "false":
		return TBool
	case "split", "builtins":
		return TArray(TString)
	case "explode", "gmtime", "localtime", "strptime", "frexp", "modf":
		return TArray(TNumber)
	case "env":
		return TMap(TString)
	case "keys", "keys_unsorted":
		return keysOf(input)
	case "indices":
		r := TArray(TNumber)
		if input.Has(KNull) {
			r = Union(r, TNull)
		}
		return r
	case "index", "rindex":
		return Union(TNumber, TNull)
	case "paths", "leaf_paths", "path":
		return tPath
	case "tostream":
		return TArray(Union(tPath, deep(input)))
	case "truncate_stream":
		return in.arg(f, 0, TNull)
	case "fromjson", "fromstream", "modulemeta":
		// 中身が実行時の文字列や値の並びで決まるので、型を定められない。
		return TUnknown
	case "map":
		return arrayOf(in.arg(f, 0, input.Iter()))
	case "map_values":
		return in.setIter(input, func(x *Type) *Type { return in.arg(f, 0, x) })
	case "select":
		in.arg(f, 0, input)
		if ks, ok := typeTest(f.Args[0]); ok {
			return narrow(input, ks)
		}
		return input
	case "values":
		return without(input, KNull)
	case "nulls":
		return narrow(input, KNull)
	case "booleans":
		return narrow(input, KBool)
	case "numbers", "finites", "normals":
		return narrow(input, KNumber)
	case "strings":
		return narrow(input, KString)
	case "arrays":
		return narrow(input, KArray)
	case "objects":
		return narrow(input, KObject)
	case "iterables":
		return narrow(input, KArray|KObject)
	case "scalars":
		return without(input, KArray|KObject)
	case "recurse":
		if n == 0 {
			return deep(input)
		}
		return fixpoint(input, func(x *Type) *Type { return in.arg(f, 0, x) })
	case "repeat", "while", "until":
		return fixpoint(input, func(x *Type) *Type { return in.arg(f, n-1, x) })
	case "sort", "unique", "sort_by", "unique_by":
		return narrow(input, KArray)
	case "group_by":
		return TArray(narrow(input, KArray))
	case "reverse":
		r := without(input, KNull|KBool|KNumber|KObject)
		if input.Has(KNull) {
			r = Union(r, TArray(nil))
		}
		return r
	case "min", "max", "min_by", "max_by":
		return Union(children(narrow(input, KArray)), TNull)
	case "first", "last", "nth":
		if n == 0 || f.Name == "nth" && n == 1 {
			return input.Index()
		}
		return in.arg(f, n-1, input)
	case "limit", "skip":
		return in.arg(f, 1, input)
	case "add":
		if n == 1 {
			return addAll(in.arg(f, 0, input))
		}
		return addAll(input.Iter())
	case "to_entries":
		return entriesOf(input)
	case "from_entries":
		return fromEntries(input)
	case "with_entries":
		return fromEntries(arrayOf(in.arg(f, 0, entriesOf(input).Iter())))
	case "flatten":
		return flatten(input, n == 0)
	case "match":
		return tMatch
	case "capture":
		return captureOf(f.Args[0])
	case "scan":
		return scanOf(f.Args[0])
	case "getpath":
		if p, ok := literalPath(f.Args[0]); ok {
			return getPath(input, p)
		}
		if steps, ok := in.pathSteps(f.Args[0], input); ok {
			t := input
			for _, k := range steps {
				t = in.indexByType(t, k)
			}
			return t
		}
		return Union(deep(input), TNull)
	case "setpath":
		if p, ok := literalPath(f.Args[0]); ok {
			v := in.arg(f, 1, input)
			return setPath(input, p, func(*Type) *Type { return v })
		}
		return TUnknown
	case "delpaths":
		return loosen(input, 0)
	case "del":
		return in.update(f.Args[0], input, func(*Type) *Type { return never })
	case "pick":
		v := in.arg(f, 0, input)
		return in.update(f.Args[0], TNull, func(*Type) *Type { return v })
	case "walk":
		return in.walk(f.Args[0], input, 0)
	case "transpose":
		return TArray(TArray(Union(children(children(input)), TNull)))
	case "combinations":
		if n == 1 {
			return TArray(children(input))
		}
		return TArray(children(children(input)))
	case "INDEX":
		if n == 1 {
			return TMap(children(input))
		}
		return TMap(in.arg(f, 0, input))
	case "JOIN":
		idx := Union(anyField(in.arg(f, 0, input)), TNull)
		if n == 2 {
			return TArray(TArray(Union(children(input), idx)))
		}
		pair := TArray(Union(in.arg(f, 1, input), idx))
		if n == 4 {
			return in.arg(f, 3, pair)
		}
		return pair
	}
	return TUnknown
}

func arrayOf(e *Type) *Type {
	if isNever(e) {
		return TArray(nil)
	}
	return TArray(e)
}

// without は t から種類 ks を除いた型。
func without(t *Type, ks Kind) *Type {
	if t.Unknown {
		return t
	}
	return narrow(t, t.Kinds&^ks)
}

// narrow は t のうち種類 ks の部分の型。
func narrow(t *Type, ks Kind) *Type {
	if t.Unknown {
		switch ks {
		case KNull:
			return TNull
		case KBool:
			return TBool
		case KNumber:
			return TNumber
		case KString:
			return TString
		case KArray:
			return TArray(TUnknown)
		case KObject:
			return TMap(TUnknown)
		}
		return TUnknown
	}
	r := &Type{Kinds: t.Kinds & ks}
	if r.Kinds&KArray != 0 {
		r.Elem = t.Elem
	}
	if r.Kinds&KObject != 0 {
		r.Fields, r.Rest = t.Fields, t.Rest
	}
	return r
}

// typeTest は select の条件が type == "…" や . == null の形なら、その種類を返す。
func typeTest(q *gojq.Query) (Kind, bool) {
	if q == nil || q.Term != nil || q.Op != gojq.OpEq && q.Op != gojq.OpNe {
		return 0, false
	}
	isType := func(q *gojq.Query) bool {
		return q.Term != nil && q.Term.Type == gojq.TermTypeFunc && q.Term.Func.Name == "type" && len(q.Term.Func.Args) == 0 && len(q.Term.SuffixList) == 0
	}
	isDot := func(q *gojq.Query) bool {
		return q.Term != nil && q.Term.Type == gojq.TermTypeIdentity && len(q.Term.SuffixList) == 0
	}
	isNull := func(q *gojq.Query) bool {
		return q.Term != nil && q.Term.Type == gojq.TermTypeNull && len(q.Term.SuffixList) == 0
	}
	kinds := map[string]Kind{"null": KNull, "boolean": KBool, "number": KNumber, "string": KString, "array": KArray, "object": KObject}
	var k Kind
	l, r := q.Left, q.Right
	if isType(r) || isNull(l) {
		l, r = r, l
	}
	switch {
	case isType(l):
		s, ok := literal(r)
		name, _ := s.(string)
		if !ok || kinds[name] == 0 {
			return 0, false
		}
		k = kinds[name]
	case isDot(l) && isNull(r):
		k = KNull
	default:
		return 0, false
	}
	if q.Op == gojq.OpNe {
		k = (KNull | KBool | KNumber | KString | KArray | KObject) &^ k
	}
	return k, true
}

// children は配列の要素とオブジェクトの値の型のユニオン。子がなければ nil。
func children(t *Type) *Type {
	if t.Unknown {
		return TUnknown
	}
	var r *Type
	if t.Kinds&KArray != 0 && t.Elem != nil {
		r = t.Elem
	}
	if t.Kinds&KObject != 0 {
		if t.Fields == nil {
			if t.Rest == nil {
				return TUnknown
			}
			r = Union(r, t.Rest)
		}
		for _, k := range sortedKeys(t.Fields) {
			r = Union(r, t.Fields[k])
		}
	}
	return r
}

// deep は .. で取り出せる値(自分とその子孫すべて)の型。
func deep(t *Type) *Type {
	return fixpoint(t, func(x *Type) *Type {
		if c := children(x); c != nil {
			return c
		}
		return never
	})
}

// anyField は分からないキーでオブジェクトを引いた結果の型。
func anyField(t *Type) *Type {
	if t.Unknown {
		return TUnknown
	}
	var r *Type
	if t.Kinds&KObject != 0 {
		r = Union(children(narrow(t, KObject)), TNull)
	}
	if t.Kinds&KNull != 0 {
		r = Union(r, TNull)
	}
	if r == nil {
		return never
	}
	return r
}

// slice は .[a:b] の型。
func slice(t *Type) *Type {
	r := narrow(t, KArray|KString|KNull)
	if isNever(r) {
		return never
	}
	return r
}

func keysOf(t *Type) *Type {
	if t.Unknown {
		return TArray(Union(TString, TNumber))
	}
	var r *Type
	if t.Kinds&KObject != 0 {
		r = Union(r, TArray(TString))
	}
	if t.Kinds&KArray != 0 {
		r = Union(r, TArray(TNumber))
	}
	if r == nil {
		return never
	}
	return r
}

func entriesOf(t *Type) *Type {
	if t.Unknown {
		return TArray(TObject(map[string]*Type{"key": Union(TString, TNumber), "value": TUnknown}))
	}
	var r *Type
	if t.Kinds&KObject != 0 {
		r = Union(r, TArray(entry(TString, children(narrow(t, KObject)))))
	}
	if t.Kinds&KArray != 0 {
		r = Union(r, TArray(entry(TNumber, t.Elem)))
	}
	if r == nil {
		return never
	}
	return r
}

func entry(key, value *Type) *Type {
	if value == nil {
		return nil
	}
	return TObject(map[string]*Type{"key": key, "value": value})
}

// fromEntries は from_entries の型。値は value、v、Value の順に探す。
func fromEntries(t *Type) *Type {
	e := t.Iter()
	if isNever(e) {
		return TObject(map[string]*Type{})
	}
	var v *Type
	switch {
	case e.Unknown:
		v = TUnknown
	case e.Fields != nil:
		v = TNull
		for _, k := range []string{"value", "v", "Value"} {
			if f, ok := e.Fields[k]; ok {
				v = f
				break
			}
		}
	default:
		v = anyField(e)
	}
	return TMap(v)
}

func addAll(e *Type) *Type {
	if isNever(e) {
		return TNull
	}
	return fixpoint(TNull, func(acc *Type) *Type { return arith(gojq.OpAdd, acc, e) })
}

// flatten は flatten の型。leaves が真(深さの指定なし)なら配列でない値だけが残る。
func flatten(t *Type, leaves bool) *Type {
	if t.Unknown {
		return TArray(TUnknown)
	}
	c := children(narrow(t, KArray))
	if c == nil {
		return TArray(nil)
	}
	all := deep(c)
	if leaves {
		return arrayOf(without(all, KArray))
	}
	return TArray(all)
}

func getPath(t *Type, p []any) *Type {
	for _, k := range p {
		switch k := k.(type) {
		case string:
			t = t.Field(k)
		default:
			t = t.Index()
		}
	}
	return t
}

func setPath(t *Type, p []any, fn func(*Type) *Type) *Type {
	if len(p) == 0 {
		return fn(t)
	}
	next := func(x *Type) *Type { return setPath(x, p[1:], fn) }
	if k, ok := p[0].(string); ok {
		return setField(t, k, next)
	}
	return setElem(t, next)
}

// loosen は、どこかのキーが消えうることを型に表す(すべての値に null を足す)。
func loosen(t *Type, depth int) *Type {
	if t.Unknown || depth > maxTypeDepth {
		return t
	}
	r := &Type{Kinds: t.Kinds}
	if t.Kinds&KArray != 0 && t.Elem != nil {
		r.Elem = loosen(t.Elem, depth+1)
	}
	if t.Kinds&KObject != 0 {
		if t.Fields != nil {
			r.Fields = map[string]*Type{}
			for k, v := range t.Fields {
				r.Fields[k] = Union(loosen(v, depth+1), TNull)
			}
		} else if t.Rest != nil {
			r.Rest = loosen(t.Rest, depth+1)
		}
	}
	return r
}

func captureOf(re *gojq.Query) *Type {
	s, ok := literal(re)
	src, _ := s.(string)
	if !ok {
		return TMap(Union(TString, TNull))
	}
	r, err := regexp.Compile(src)
	if err != nil {
		return TMap(Union(TString, TNull))
	}
	fields := map[string]*Type{}
	for _, name := range r.SubexpNames() {
		if name != "" {
			fields[name] = Union(TString, TNull)
		}
	}
	return TObject(fields)
}

func scanOf(re *gojq.Query) *Type {
	groups := TArray(Union(TString, TNull))
	s, ok := literal(re)
	src, _ := s.(string)
	if !ok {
		return Union(TString, groups)
	}
	r, err := regexp.Compile(src)
	if err != nil {
		return Union(TString, groups)
	}
	if r.NumSubexp() == 0 {
		return TString
	}
	return groups
}

// walk は walk(f) の型。子を先に変換してから、自分に f を適用する。
func (in *inferer) walk(f *gojq.Query, t *Type, depth int) *Type {
	if t.Unknown || depth > maxTypeDepth {
		return in.query(f, t)
	}
	r := without(t, KArray|KObject)
	if t.Kinds&KArray != 0 {
		var e *Type
		if t.Elem != nil {
			e = in.walk(f, t.Elem, depth+1)
		}
		r = Union(r, arrayOf(e))
	}
	if t.Kinds&KObject != 0 {
		if t.Fields != nil {
			fs := map[string]*Type{}
			for k, v := range t.Fields {
				fs[k] = in.walk(f, v, depth+1)
			}
			r = Union(r, TObject(fs))
		} else if t.Rest != nil {
			r = Union(r, TMap(in.walk(f, t.Rest, depth+1)))
		} else {
			r = Union(r, TMap(nil))
		}
	}
	return in.query(f, r)
}

// arith は算術演算の結果の型。左右の種類の組み合わせごとに求めてユニオンにする。
func arith(op gojq.Operator, l, r *Type) *Type {
	if isNever(l) || isNever(r) {
		return never
	}
	if l.Unknown || r.Unknown {
		return TUnknown
	}
	var out *Type
	for _, lk := range kindsOf(l) {
		for _, rk := range kindsOf(r) {
			out = Union(out, arith1(op, narrow(l, lk), narrow(r, rk)))
		}
	}
	if out == nil {
		return never
	}
	return out
}

func kindsOf(t *Type) []Kind {
	var ks []Kind
	for k := KNull; k <= KObject; k <<= 1 {
		if t.Kinds&k != 0 {
			ks = append(ks, k)
		}
	}
	return ks
}

func arith1(op gojq.Operator, l, r *Type) *Type {
	both := func(k Kind) bool { return l.Kinds == k && r.Kinds == k }
	switch op {
	case gojq.OpAdd:
		switch {
		case l.Kinds == KNull:
			return r
		case r.Kinds == KNull:
			return l
		case both(KNumber), both(KString):
			return l
		case both(KArray):
			return Union(l, r)
		case both(KObject):
			return mergeObjects(l, r, false, 0)
		}
	case gojq.OpSub:
		switch {
		case both(KNumber):
			return TNumber
		case both(KArray):
			return l
		}
	case gojq.OpMul:
		switch {
		case both(KNumber):
			return TNumber
		case l.Kinds == KString && r.Kinds == KNumber, l.Kinds == KNumber && r.Kinds == KString:
			return Union(TString, TNull)
		case both(KObject):
			return mergeObjects(l, r, true, 0)
		}
	case gojq.OpDiv:
		switch {
		case both(KNumber):
			return TNumber
		case both(KString):
			return TArray(TString)
		}
	case gojq.OpMod:
		if both(KNumber) {
			return TNumber
		}
	}
	return nil
}

// mergeObjects はオブジェクトどうしの + (deep が偽)と * (deep が真)の型。
func mergeObjects(l, r *Type, deepMerge bool, depth int) *Type {
	if depth > maxTypeDepth {
		return TMap(nil)
	}
	if l.Fields == nil || r.Fields == nil {
		var rest *Type
		for _, c := range []*Type{children(l), children(r)} {
			if c != nil {
				rest = Union(rest, c)
			}
		}
		if rest == nil || rest.Unknown || l.Fields == nil && l.Rest == nil || r.Fields == nil && r.Rest == nil {
			return TMap(nil)
		}
		return TMap(rest)
	}
	fs := maps.Clone(l.Fields)
	for k, rv := range r.Fields {
		lv, ok := l.Fields[k]
		if !deepMerge || !ok || rv.Unknown || lv.Unknown || !lv.Has(KObject) || !rv.Has(KObject) {
			fs[k] = rv
			continue
		}
		v := without(rv, KObject)
		v = Union(v, mergeObjects(narrow(lv, KObject), narrow(rv, KObject), true, depth+1))
		if lv.Kinds&^KObject != 0 {
			v = Union(v, narrow(rv, KObject))
		}
		fs[k] = v
	}
	return TObject(fs)
}

// assign は代入(=, |=, +=, …)の結果の型。
func (in *inferer) assign(q *gojq.Query, input *Type) *Type {
	var fn func(*Type) *Type
	switch q.Op {
	case gojq.OpModify:
		fn = func(x *Type) *Type { return in.query(q.Right, x) }
	default:
		v := in.query(q.Right, input)
		if isNever(v) {
			return never
		}
		switch q.Op {
		case gojq.OpAssign:
			fn = func(*Type) *Type { return v }
		case gojq.OpUpdateAlt:
			fn = func(x *Type) *Type { return Union(without(x, KNull), v) }
		default:
			op := map[gojq.Operator]gojq.Operator{
				gojq.OpUpdateAdd: gojq.OpAdd, gojq.OpUpdateSub: gojq.OpSub, gojq.OpUpdateMul: gojq.OpMul,
				gojq.OpUpdateDiv: gojq.OpDiv, gojq.OpUpdateMod: gojq.OpMod,
			}[q.Op]
			fn = func(x *Type) *Type { return arith(op, x, v) }
		}
	}
	return in.update(q.Left, input, fn)
}

// update は、パス式 q が指す場所の値を fn で置き換えた結果の型。
// fn が値を返さない(never)場所は消える。パス式として扱えないものは不定にする。
func (in *inferer) update(q *gojq.Query, t *Type, fn func(*Type) *Type) *Type {
	if q == nil {
		return fn(t)
	}
	if t.Unknown {
		return TUnknown
	}
	defer in.leave()
	if !in.enter() {
		return TUnknown
	}
	for _, fd := range q.FuncDefs {
		in = in.define(fd)
	}
	if q.Term != nil {
		return in.updateTerm(q.Term, t, fn)
	}
	switch q.Op {
	case gojq.OpPipe:
		if len(q.Patterns) > 0 {
			return in.bindPatterns(q.Patterns, in.query(q.Left, t)).update(q.Right, t, fn)
		}
		return in.update(q.Left, t, func(x *Type) *Type { return in.update(q.Right, x, fn) })
	case gojq.OpComma:
		return in.update(q.Right, in.update(q.Left, t, fn), fn)
	case gojq.OpAlt:
		return Union(in.update(q.Left, t, fn), in.update(q.Right, t, fn))
	}
	return TUnknown
}

func (in *inferer) updateTerm(term *gojq.Term, t *Type, fn func(*Type) *Type) *Type {
	root := t
	var suffixes func(list []*gojq.Suffix, x *Type) *Type
	suffixes = func(list []*gojq.Suffix, x *Type) *Type {
		if len(list) == 0 {
			return fn(x)
		}
		next := func(y *Type) *Type { return suffixes(list[1:], y) }
		switch s := list[0]; {
		case s.Iter:
			return in.setIter(x, next)
		case s.Index != nil:
			return in.setIndex(s.Index, x, root, next)
		}
		return next(x)
	}
	chain := func(x *Type) *Type { return suffixes(term.SuffixList, x) }
	switch term.Type {
	case gojq.TermTypeIdentity:
		return chain(t)
	case gojq.TermTypeRecurse:
		return updateDeep(t, chain, 0)
	case gojq.TermTypeIndex:
		return in.setIndex(term.Index, t, root, chain)
	case gojq.TermTypeQuery:
		return in.update(term.Query, t, chain)
	case gojq.TermTypeTry:
		return in.update(term.Try.Body, t, chain)
	case gojq.TermTypeIf:
		r := in.update(term.If.Then, t, chain)
		for _, e := range term.If.Elif {
			r = Union(r, in.update(e.Then, t, chain))
		}
		return Union(r, in.update(term.If.Else, t, chain))
	case gojq.TermTypeFunc:
		return in.updateFunc(term.Func, t, chain)
	}
	return TUnknown
}

func (in *inferer) updateFunc(f *gojq.Func, t *Type, fn func(*Type) *Type) *Type {
	if c := in.funcs[funcKey(f.Name, len(f.Args))]; c != nil {
		switch {
		case c.body != nil:
			return c.env.update(c.body, t, fn)
		case c.def != nil:
			env, _ := in.bindArgs(c, f, t)
			return env.update(c.def.Body, t, fn)
		}
		return TUnknown
	}
	n := len(f.Args)
	switch f.Name {
	case "empty":
		return t
	case "error":
		return never
	case "select":
		ks, ok := typeTest(f.Args[0])
		if !ok {
			return Union(t, fn(t))
		}
		return Union(t, fn(narrow(t, ks)))
	case "values", "nulls", "booleans", "numbers", "strings", "arrays", "objects", "iterables", "scalars", "finites", "normals":
		return Union(t, fn(in.builtin(f, t)))
	case "recurse":
		if n == 0 {
			return updateDeep(t, fn, 0)
		}
	case "first", "last":
		if n == 0 {
			return setElem(t, fn)
		}
		return in.update(f.Args[0], t, fn)
	case "nth":
		if n == 1 {
			return setElem(t, fn)
		}
		return in.update(f.Args[1], t, fn)
	case "limit", "skip":
		return in.update(f.Args[1], t, fn)
	case "getpath":
		if p, ok := literalPath(f.Args[0]); ok {
			return setPath(t, p, fn)
		}
	}
	return TUnknown
}

func (in *inferer) setIndex(i *gojq.Index, t, root *Type, fn func(*Type) *Type) *Type {
	if key, ok := literalKey(i); ok {
		if k, ok := key.(string); ok {
			return setField(t, k, fn)
		}
		return setElem(t, fn)
	}
	switch {
	case i.Str != nil:
		in.str(i.Str, root)
		return setAnyField(t, fn)
	case i.IsSlice:
		in.query(i.Start, root)
		in.query(i.End, root)
		return setSlice(t, fn)
	}
	k := in.query(i.Start, root)
	if k.Unknown {
		return TUnknown
	}
	var r *Type
	if k.Has(KString) {
		r = Union(r, setAnyField(t, fn))
	}
	if k.Has(KNumber) {
		r = Union(r, setElem(t, fn))
	}
	if k.Has(KObject) {
		r = Union(r, setSlice(t, fn))
	}
	if r == nil {
		return never
	}
	return r
}

func setField(t *Type, key string, fn func(*Type) *Type) *Type {
	var r *Type
	if t.Kinds&KObject != 0 {
		if t.Fields != nil {
			fs := maps.Clone(t.Fields)
			old, ok := fs[key]
			if !ok {
				old = TNull
			}
			if v := fn(old); isNever(v) {
				delete(fs, key)
			} else {
				fs[key] = v
			}
			r = TObject(fs)
		} else if t.Rest == nil {
			r = TMap(nil)
		} else {
			r = TMap(Union(t.Rest, fn(Union(t.Rest, TNull))))
		}
	}
	if t.Kinds&KNull != 0 {
		if v := fn(TNull); isNever(v) {
			r = Union(r, TNull)
		} else {
			r = Union(r, TObject(map[string]*Type{key: v}))
		}
	}
	if r == nil {
		return never
	}
	return r
}

// setElem は配列の要素 1 つを置き換えた型。範囲外の添字なら null で埋まる。
func setElem(t *Type, fn func(*Type) *Type) *Type {
	var r *Type
	if t.Kinds&KArray != 0 {
		old := TNull
		if t.Elem != nil {
			old = Union(t.Elem, TNull)
		}
		r = arrayOf(Union(t.Elem, fn(old)))
	}
	if t.Kinds&KNull != 0 {
		if v := fn(TNull); isNever(v) {
			r = Union(r, TNull)
		} else {
			r = Union(r, TArray(Union(v, TNull)))
		}
	}
	if r == nil {
		return never
	}
	return r
}

func (in *inferer) setIter(t *Type, fn func(*Type) *Type) *Type {
	if t.Unknown {
		return TUnknown
	}
	r := narrow(t, KNull)
	if t.Kinds&KArray != 0 {
		if t.Elem == nil {
			r = Union(r, TArray(nil))
		} else {
			r = Union(r, arrayOf(fn(t.Elem)))
		}
	}
	if t.Kinds&KObject != 0 {
		switch {
		case t.Fields != nil:
			fs := map[string]*Type{}
			for k, v := range t.Fields {
				if nv := fn(v); !isNever(nv) {
					fs[k] = nv
				}
			}
			r = Union(r, TObject(fs))
		case t.Rest != nil:
			r = Union(r, TMap(fn(t.Rest)))
		default:
			r = Union(r, TMap(nil))
		}
	}
	if isNever(r) {
		return never
	}
	return r
}

func setAnyField(t *Type, fn func(*Type) *Type) *Type {
	var r *Type
	if t.Kinds&KObject != 0 {
		old := children(narrow(t, KObject))
		v := fn(Union(old, TNull))
		if old != nil && old.Unknown {
			r = TMap(nil)
		} else {
			r = TMap(Union(old, v))
		}
	}
	if t.Kinds&KNull != 0 {
		if v := fn(TNull); isNever(v) {
			r = Union(r, TNull)
		} else {
			r = Union(r, TMap(v))
		}
	}
	if r == nil {
		return never
	}
	return r
}

func setSlice(t *Type, fn func(*Type) *Type) *Type {
	var r *Type
	if t.Kinds&KArray != 0 {
		v := children(narrow(fn(narrow(t, KArray)), KArray))
		r = arrayOf(Union(t.Elem, v))
	}
	if t.Kinds&KNull != 0 {
		r = Union(r, arrayOf(children(narrow(fn(TNull), KArray))))
	}
	if r == nil {
		return never
	}
	return r
}

// updateDeep は .. |= f の型。自分に f を適用してから、その子に同じことをする。
func updateDeep(t *Type, fn func(*Type) *Type, depth int) *Type {
	if depth > maxTypeDepth {
		return TUnknown
	}
	t = fn(t)
	if t.Unknown || isNever(t) {
		return t
	}
	r := without(t, KArray|KObject)
	if t.Kinds&KArray != 0 {
		var e *Type
		if t.Elem != nil {
			e = updateDeep(t.Elem, fn, depth+1)
		}
		r = Union(r, arrayOf(e))
	}
	if t.Kinds&KObject != 0 {
		switch {
		case t.Fields != nil:
			fs := map[string]*Type{}
			for k, v := range t.Fields {
				if nv := updateDeep(v, fn, depth+1); !isNever(nv) {
					fs[k] = nv
				}
			}
			r = Union(r, TObject(fs))
		case t.Rest != nil:
			r = Union(r, TMap(updateDeep(t.Rest, fn, depth+1)))
		default:
			r = Union(r, TMap(nil))
		}
	}
	return r
}

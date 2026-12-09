package scenario

import (
	"fmt"
	"maps"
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
	if k, ok := in.indexKey(i, root); ok {
		return getKey(v, k)
	}
	return slice(v)
}

// key は添字。定数なら lit に値(文字列か数)を、そうでなければ typ に型を持つ。
type key struct {
	lit any
	typ *Type
}

// indexKey は添字を読む。.[a:b] なら偽を返す。
func (in *inferer) indexKey(i *gojq.Index, root *Type) (key, bool) {
	if lit, ok := literalKey(i); ok {
		return key{lit: lit}, true
	}
	switch {
	case i.Str != nil:
		in.str(i.Str, root)
		return key{typ: TString}, true
	case i.IsSlice:
		in.query(i.Start, root)
		in.query(i.End, root)
		return key{}, false
	}
	return key{typ: in.query(i.Start, root)}, true
}

// getKey は v[k] の型。
func getKey(v *Type, k key) *Type {
	switch l := k.lit.(type) {
	case string:
		return v.Field(l)
	case float64:
		return v.Index()
	}
	return indexByType(v, k.typ)
}

// indexByType は、型 k の添字で v を引いた結果の型。
func indexByType(v, k *Type) *Type {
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
	if q == nil || q.Term == nil || len(q.FuncDefs) > 0 {
		return nil, false
	}
	return literalTerm(q.Term)
}

func literalTerm(t *gojq.Term) (any, bool) {
	if len(t.SuffixList) > 0 {
		return nil, false
	}
	switch t.Type {
	case gojq.TermTypeString:
		if t.Str != nil && len(t.Str.Queries) == 0 {
			return t.Str.Str, true
		}
	case gojq.TermTypeNumber:
		if f, err := strconv.ParseFloat(t.Number, 64); err == nil {
			return f, true
		}
	case gojq.TermTypeUnary: // -1 は 1 に単項の - を付けたもの
		if f, ok := literalTerm(t.Unary.Term); ok {
			if n, ok := f.(float64); ok {
				if t.Unary.Op == gojq.OpSub {
					n = -n
				}
				return n, true
			}
		}
	case gojq.TermTypeQuery:
		return literal(t.Query)
	}
	return nil, false
}

// pathSteps は [式, 式, …] の形のパスの各要素を読む。
func (in *inferer) pathSteps(q *gojq.Query, input *Type) ([]key, bool) {
	if q == nil || q.Term == nil || q.Term.Type != gojq.TermTypeArray || len(q.Term.SuffixList) > 0 {
		return nil, false
	}
	var out []key
	var walk func(*gojq.Query)
	walk = func(q *gojq.Query) {
		switch {
		case q == nil:
		case q.Term == nil && q.Op == gojq.OpComma:
			walk(q.Left)
			walk(q.Right)
		default:
			if lit, ok := literal(q); ok {
				out = append(out, key{lit: lit})
			} else {
				out = append(out, key{typ: in.query(q, input)})
			}
		}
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

// canBeKey は、その型の値がオブジェクトのキーになりうるか(キーは文字列だけ)。
func canBeKey(t *Type) bool { return t.Unknown || t.Kinds&KString != 0 }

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
			if !canBeKey(in.query(kv.KeyQuery, input)) {
				return never
			}
			known = false
		case kv.Val != nil && strings.HasPrefix(kv.Key, "$"): // {$k: v} のキーは変数 $k の値
			if !canBeKey(in.fn(&gojq.Func{Name: kv.Key}, input)) {
				return never
			}
			known = false
		}
		var vt *Type
		switch {
		case kv.Val != nil:
			vt = in.query(kv.Val, input)
		case known && strings.HasPrefix(kv.Key, "$"): // {$x} は変数。{"$x"} はキー "$x"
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

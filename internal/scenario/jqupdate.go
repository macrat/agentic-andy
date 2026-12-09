package scenario

import (
	"maps"

	"github.com/itchyny/gojq"
)

// updateOps は算術の代入演算子(+= など)に対応する演算子。
var updateOps = map[gojq.Operator]gojq.Operator{
	gojq.OpUpdateAdd: gojq.OpAdd, gojq.OpUpdateSub: gojq.OpSub, gojq.OpUpdateMul: gojq.OpMul,
	gojq.OpUpdateDiv: gojq.OpDiv, gojq.OpUpdateMod: gojq.OpMod,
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
			op := updateOps[q.Op]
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
			return setIter(x, next)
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
			return maybe(t, fn(t))
		}
		return maybe(t, fn(narrow(t, ks)))
	case "values", "nulls", "booleans", "numbers", "strings", "arrays", "objects", "iterables", "scalars", "finites", "normals":
		return maybe(t, fn(in.builtin(f, t)))
	case "recurse":
		if n == 0 {
			return updateDeep(t, fn, 0)
		}
	case "first", "last":
		if n == 0 {
			if f.Name == "first" {
				return setElem(t, fn, atHead)
			}
			return setElem(t, fn, atTail)
		}
		return in.update(f.Args[0], t, fn)
	case "nth":
		if n == 1 {
			return setElem(t, fn, anywhere)
		}
		return in.update(f.Args[1], t, fn)
	case "limit", "skip":
		return in.update(f.Args[1], t, fn)
	case "getpath":
		if steps, ok := in.pathSteps(f.Args[0], t); ok {
			return setPath(t, steps, fn)
		}
	}
	return TUnknown
}

// maybe は、当てはまるときだけ fn で置き換える t の型。fn が消す(値を返さない)なら、消えたかもしれないので
// null も含める(消えたキーを読むと null)。
func maybe(t, v *Type) *Type {
	if isNever(v) {
		return Union(t, TNull)
	}
	return Union(t, v)
}

func (in *inferer) setIndex(i *gojq.Index, t, root *Type, fn func(*Type) *Type) *Type {
	if k, ok := in.indexKey(i, root); ok {
		return setKey(t, k, fn)
	}
	return setSlice(t, fn)
}

// setKey は t[k] を fn で置き換えた型。
func setKey(t *Type, k key, fn func(*Type) *Type) *Type {
	switch l := k.lit.(type) {
	case string:
		return setField(t, l, fn)
	case float64:
		switch {
		case l >= 1:
			return setElem(t, fn, anywhere)
		case l <= -1: // 添字は整数に切り捨てる
			return setElem(t, fn, atTail)
		}
		return setElem(t, fn, atHead)
	}
	if k.typ.Unknown {
		return TUnknown
	}
	var r *Type
	if k.typ.Has(KString) {
		r = Union(r, setAnyField(t, fn))
	}
	if k.typ.Has(KNumber) {
		r = Union(r, setElem(t, fn, anywhere))
	}
	if k.typ.Has(KObject) {
		r = Union(r, setSlice(t, fn))
	}
	if r == nil {
		return never
	}
	return r
}

func setPath(t *Type, p []key, fn func(*Type) *Type) *Type {
	if len(p) == 0 {
		return fn(t)
	}
	return setKey(t, p[0], func(x *Type) *Type { return setPath(x, p[1:], fn) })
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

// elemAt は、setElem で置き換える要素の位置。
type elemAt int

const (
	atHead   elemAt = iota // 先頭(.[0]、first)。範囲外でも null で埋まらない
	atTail                 // 末尾から数えた位置(負の添字、last)。null と空の配列では、消すほかはエラー
	anywhere               // 1 以上か、わからない添字(nth など)。範囲外なら null で埋まる
)

// setElem は配列の要素 1 つを置き換えた型。
func setElem(t *Type, fn func(*Type) *Type, at elemAt) *Type {
	var r *Type
	switch {
	case t.Kinds&KArray == 0:
	case at == atTail: // 空の配列では、消すほかはエラー
		if t.Elem != nil {
			r = arrayOf(Union(t.Elem, fn(t.Elem)))
		} else if isNever(fn(TNull)) {
			r = narrow(t, KArray)
		}
	default: // 範囲外なら null を置き換える
		old := TNull
		if t.Elem != nil {
			old = Union(t.Elem, TNull)
		}
		r = arrayOf(Union(t.Elem, fn(old)))
		if at == anywhere {
			r = arrayOf(Union(r.Elem, TNull))
		}
	}
	if t.Kinds&KNull != 0 {
		switch v := fn(TNull); {
		case isNever(v): // 消すなら null のまま
			r = Union(r, TNull)
		case at == atTail:
		case at == anywhere:
			r = Union(r, TArray(Union(v, TNull)))
		default:
			r = Union(r, TArray(v))
		}
	}
	if r == nil {
		return never
	}
	return r
}

// setIter は .[] の指す値を fn で置き換えた型。
func setIter(t *Type, fn func(*Type) *Type) *Type {
	if t.Unknown {
		return TUnknown
	}
	r := Union(narrow(t, KNull), mapChildren(narrow(t, KArray|KObject), fn))
	if isNever(r) {
		return never
	}
	return r
}

func setAnyField(t *Type, fn func(*Type) *Type) *Type {
	var r *Type
	if t.Kinds&KObject != 0 {
		old := t.values()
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
		v := fn(narrow(t, KArray)).elems()
		r = arrayOf(Union(t.Elem, v))
	}
	if t.Kinds&KNull != 0 {
		r = Union(r, arrayOf(fn(TNull).elems()))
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
	return mapChildren(fn(t), func(x *Type) *Type { return updateDeep(x, fn, depth+1) })
}

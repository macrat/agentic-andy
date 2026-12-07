package scenario

import (
	"maps"
	"regexp"
	"strings"

	"github.com/itchyny/gojq"
)

// mathFuncs は数を返す数学の組み込み関数。
var mathFuncs = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(`sin cos tan asin acos atan sinh cosh tanh asinh acosh atanh
		floor round nearbyint rint ceil trunc significand fabs sqrt cbrt exp exp10 exp2 expm1
		log log10 log1p log2 logb gamma tgamma lgamma erf erfc j0 j1 y0 y1 atan2 copysign drem
		fdim fmax fmin fmod hypot jn nextafter nexttoward remainder ldexp scalb scalbln yn pow fma`) {
		m[n] = true
	}
	return m
}()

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
		return setIter(input, func(x *Type) *Type { return in.arg(f, 0, x) })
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
		return Union(input.elems(), TNull)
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
		steps, ok := in.pathSteps(f.Args[0], input)
		if !ok {
			return Union(deep(input), TNull)
		}
		t := input
		for _, k := range steps {
			t = getKey(t, k)
		}
		return t
	case "setpath":
		steps, ok := in.pathSteps(f.Args[0], input)
		if !ok {
			return TUnknown
		}
		v := in.arg(f, 1, input)
		return setPath(input, steps, func(*Type) *Type { return v })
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
		return TArray(TArray(Union(input.children().children(), TNull)))
	case "combinations":
		if n == 1 {
			return TArray(input.children())
		}
		return TArray(input.children().children())
	case "INDEX":
		if n == 1 {
			return TMap(input.children())
		}
		return TMap(in.arg(f, 0, input))
	case "JOIN":
		idx := Union(anyField(in.arg(f, 0, input)), TNull)
		if n == 2 {
			return TArray(TArray(Union(input.children(), idx)))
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

// deep は .. で取り出せる値(自分とその子孫すべて)の型。
func deep(t *Type) *Type {
	return fixpoint(t, func(x *Type) *Type {
		if c := x.children(); c != nil {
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
		r = Union(t.values(), TNull)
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
		r = Union(r, TArray(entry(TString, t.values())))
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

// fromEntries は from_entries の型。値は value、なければ Value(gojq と同じ)。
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
		for _, k := range []string{"value", "Value"} {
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
	if t.Kinds&(KArray|KObject) == 0 {
		return never // 配列とオブジェクトのほかは平らにできない
	}
	// 平らにするのは配列とオブジェクトの値の中の配列だけで、中のオブジェクトはそのまま残す。
	c := t.children()
	if c == nil {
		return TArray(nil)
	}
	all := fixpoint(c, func(x *Type) *Type {
		if e := x.elems(); e != nil {
			return e
		}
		return never
	})
	if leaves {
		return arrayOf(without(all, KArray))
	}
	return TArray(all)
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
	if depth > maxTypeDepth {
		return in.query(f, t)
	}
	return in.query(f, mapChildren(t, func(x *Type) *Type { return in.walk(f, x, depth+1) }))
}

// mapChildren は、配列の要素とオブジェクトの値を fn で変換した型。ほかの種類はそのまま残す。
// fn が値を返さない(never)オブジェクトのキーは消える。
func mapChildren(t *Type, fn func(*Type) *Type) *Type {
	if t.Unknown {
		return t
	}
	r := without(t, KArray|KObject)
	if t.Kinds&KArray != 0 {
		var e *Type
		if t.Elem != nil {
			e = fn(t.Elem)
		}
		r = Union(r, arrayOf(e))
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
	return r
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
		for _, c := range []*Type{l.values(), r.values()} {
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

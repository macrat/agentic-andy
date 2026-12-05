package scenario

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Kind は JSON の値の種類。Type は Kind の集まり(ユニオン型)で表す。
type Kind uint8

const (
	KNull Kind = 1 << iota
	KBool
	KNumber
	KString
	KArray
	KObject
)

const kindAll = KNull | KBool | KNumber | KString | KArray | KObject

// Type は値の型。Unknown が真なら「不定」で、ほかのフィールドは意味を持たない。
// Elem は配列の要素の型、Fields はオブジェクトの各キーの型。
// Fields が nil のオブジェクトはキーが分からないことを表し、Rest にその値の型を持つ。
type Type struct {
	Unknown bool
	Kinds   Kind
	Elem    *Type
	Fields  map[string]*Type
	Rest    *Type
	// text は JSON から読み直した型の表記。保存した静的チェックの結果を表示するためだけに使う。
	text string
}

var (
	TUnknown = &Type{Unknown: true}
	TNull    = &Type{Kinds: KNull}
	TBool    = &Type{Kinds: KBool}
	TNumber  = &Type{Kinds: KNumber}
	TString  = &Type{Kinds: KString}
)

func TArray(elem *Type) *Type { return &Type{Kinds: KArray, Elem: elem} }

func TObject(fields map[string]*Type) *Type { return &Type{Kinds: KObject, Fields: fields} }

// TMap はキーの分からないオブジェクト。
func TMap(rest *Type) *Type { return &Type{Kinds: KObject, Rest: rest} }

func (t *Type) Has(k Kind) bool { return t.Unknown || t.Kinds&k != 0 }

// Only は、t が ks に含まれる種類だけからなるかを返す。不定なら偽。
func (t *Type) Only(ks Kind) bool { return !t.Unknown && t.Kinds != 0 && t.Kinds&^ks == 0 }

// Union は 2 つの型のユニオン。
func Union(a, b *Type) *Type { return union(a, b, 0) }

const maxTypeDepth = 8

func union(a, b *Type, depth int) *Type {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case a.Unknown || b.Unknown || depth > maxTypeDepth:
		return TUnknown
	}
	t := &Type{Kinds: a.Kinds | b.Kinds}
	if t.Kinds&KArray != 0 {
		t.Elem = union(a.Elem, b.Elem, depth+1)
	}
	if t.Kinds&KObject != 0 {
		ao, bo := a.Kinds&KObject != 0, b.Kinds&KObject != 0
		switch {
		case ao && bo && a.Fields != nil && b.Fields != nil:
			t.Fields = map[string]*Type{}
			for k, v := range a.Fields {
				if w, ok := b.Fields[k]; ok {
					t.Fields[k] = union(v, w, depth+1)
				} else {
					t.Fields[k] = union(v, TNull, depth+1)
				}
			}
			for k, w := range b.Fields {
				if _, ok := a.Fields[k]; !ok {
					t.Fields[k] = union(w, TNull, depth+1)
				}
			}
		case ao && !bo:
			t.Fields, t.Rest = a.Fields, a.Rest
		case bo && !ao:
			t.Fields, t.Rest = b.Fields, b.Rest
		default:
			t.Rest = union(a.valueType(), b.valueType(), depth+1)
		}
	}
	return t
}

// valueType はオブジェクトの値になりうる型のユニオン。
func (t *Type) valueType() *Type {
	if t.Unknown {
		return TUnknown
	}
	if t.Fields == nil {
		if t.Rest == nil {
			return TUnknown
		}
		return t.Rest
	}
	var u *Type
	for _, k := range sortedKeys(t.Fields) {
		u = Union(u, t.Fields[k])
	}
	if u == nil {
		return TNull
	}
	return u
}

// Field はオブジェクトのキー key を引いた結果の型。オブジェクトでなければ null を含む。
func (t *Type) Field(key string) *Type {
	if t.Unknown {
		return TUnknown
	}
	var r *Type
	if t.Kinds&KObject != 0 {
		if t.Fields != nil {
			if f, ok := t.Fields[key]; ok {
				r = f
			} else {
				r = TNull
			}
		} else {
			r = Union(t.Rest, TNull)
			if t.Rest == nil {
				r = TUnknown
			}
		}
	}
	if t.Kinds&KNull != 0 {
		r = Union(r, TNull)
	}
	if r == nil {
		return TNull
	}
	return r
}

// Index は配列の要素を引いた結果の型。
func (t *Type) Index() *Type {
	if t.Unknown {
		return TUnknown
	}
	var r *Type
	if t.Kinds&KArray != 0 {
		r = Union(t.Elem, TNull)
		if t.Elem == nil {
			r = TNull
		}
	}
	if t.Kinds&KNull != 0 {
		r = Union(r, TNull)
	}
	if r == nil {
		return TNull
	}
	return r
}

// Iter は .[] で取り出せる値の型。
func (t *Type) Iter() *Type {
	if t.Unknown {
		return TUnknown
	}
	var r *Type
	if t.Kinds&KArray != 0 {
		if t.Elem == nil {
			r = TNull
		} else {
			r = t.Elem
		}
	}
	if t.Kinds&KObject != 0 {
		r = Union(r, t.valueType())
	}
	if r == nil {
		return TUnknown
	}
	return r
}

func (t *Type) String() string {
	if t == nil {
		return "null"
	}
	if t.text != "" {
		return t.text
	}
	if t.Unknown {
		return "不定"
	}
	var parts []string
	if t.Kinds&KNull != 0 {
		parts = append(parts, "null")
	}
	if t.Kinds&KBool != 0 {
		parts = append(parts, "boolean")
	}
	if t.Kinds&KNumber != 0 {
		parts = append(parts, "number")
	}
	if t.Kinds&KString != 0 {
		parts = append(parts, "string")
	}
	if t.Kinds&KArray != 0 {
		if t.Elem == nil {
			parts = append(parts, "[]")
		} else {
			e := t.Elem.String()
			if strings.Contains(e, " | ") {
				e = "(" + e + ")"
			}
			parts = append(parts, e+"[]")
		}
	}
	if t.Kinds&KObject != 0 {
		if t.Fields == nil {
			if t.Rest == nil {
				parts = append(parts, "object")
			} else {
				parts = append(parts, "{[string]: "+t.Rest.String()+"}")
			}
		} else {
			var fs []string
			for _, k := range sortedKeys(t.Fields) {
				fs = append(fs, fmt.Sprintf("%s: %s", quoteKey(k), t.Fields[k]))
			}
			parts = append(parts, "{"+strings.Join(fs, ", ")+"}")
		}
	}
	if len(parts) == 0 {
		return "never"
	}
	return strings.Join(parts, " | ")
}

func quoteKey(k string) string {
	if k != "" && strings.IndexFunc(k, func(r rune) bool {
		return !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) < 0 {
		return k
	}
	b, _ := json.Marshal(k)
	return string(b)
}

func (t *Type) MarshalJSON() ([]byte, error) { return json.Marshal(t.String()) }

// UnmarshalJSON は MarshalJSON で書いた表記を読む。読んだ型は表示にだけ使える。
func (t *Type) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &t.text) }

// Equal は 2 つの型が同じかを返す。
func (t *Type) Equal(u *Type) bool { return t.String() == u.String() }

// TypeOf は具体的な値の型。
func TypeOf(v any) *Type { return typeOf(v, 0) }

func typeOf(v any, depth int) *Type {
	if depth > maxTypeDepth {
		return TUnknown
	}
	switch v := v.(type) {
	case nil:
		return TNull
	case bool:
		return TBool
	case float64, int, int64, json.Number:
		return TNumber
	case string:
		return TString
	case []any:
		var e *Type
		for _, x := range v {
			e = Union(e, typeOf(x, depth+1))
		}
		return TArray(e)
	case map[string]any:
		fs := map[string]*Type{}
		for k, x := range v {
			fs[k] = typeOf(x, depth+1)
		}
		return TObject(fs)
	}
	return TUnknown
}

// FromSchema は JSON Schema(LLM の構造化出力などで使う部分集合)から型を作る。
func FromSchema(s map[string]any) *Type { return fromSchema(s, 0) }

func fromSchema(s map[string]any, depth int) *Type {
	if s == nil || depth > maxTypeDepth {
		return TUnknown
	}
	if e, ok := s["enum"].([]any); ok {
		var t *Type
		for _, v := range e {
			t = Union(t, TypeOf(v))
		}
		if t != nil {
			return t
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if alts, ok := s[key].([]any); ok {
			var t *Type
			for _, a := range alts {
				m, _ := a.(map[string]any)
				t = Union(t, fromSchema(m, depth+1))
			}
			if t != nil {
				return t
			}
		}
	}
	var names []string
	switch v := s["type"].(type) {
	case string:
		names = []string{v}
	case []any:
		for _, x := range v {
			if n, ok := x.(string); ok {
				names = append(names, n)
			}
		}
	}
	if len(names) == 0 {
		return TUnknown
	}
	var t *Type
	for _, n := range names {
		switch n {
		case "null":
			t = Union(t, TNull)
		case "boolean":
			t = Union(t, TBool)
		case "number", "integer":
			t = Union(t, TNumber)
		case "string":
			t = Union(t, TString)
		case "array":
			items, _ := s["items"].(map[string]any)
			t = Union(t, TArray(fromSchema(items, depth+1)))
		case "object":
			props, ok := s["properties"].(map[string]any)
			if !ok {
				t = Union(t, TMap(TUnknown))
				continue
			}
			required := map[string]bool{}
			if rs, ok := s["required"].([]any); ok {
				for _, r := range rs {
					if n, ok := r.(string); ok {
						required[n] = true
					}
				}
			}
			fs := map[string]*Type{}
			for k, p := range props {
				m, _ := p.(map[string]any)
				ft := fromSchema(m, depth+1)
				if !required[k] {
					ft = Union(ft, TNull)
				}
				fs[k] = ft
			}
			t = Union(t, TObject(fs))
		default:
			return TUnknown
		}
	}
	return t
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sortedSet は重複を除いて並べた文字列の列。
func sortedSet(xs []string) []string {
	out := slices.Clone(xs)
	slices.Sort(out)
	return slices.Compact(out)
}

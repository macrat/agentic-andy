package scenario

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/origin"
	"github.com/macrat/agentic-andy/internal/schema"
)

// Load は JSON をシナリオとして読み、スキーマでは表せない決まりも確かめる。
func Load(raw []byte, catalog *op.Catalog) (*Scenario, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, diag.List{{Message: "JSON として読めません: " + err.Error()}}
	}
	p := &parser{catalog: catalog}
	s := p.scenario(v)
	if len(p.errs) > 0 {
		return nil, p.errs
	}
	if errs := Check(s); len(errs) > 0 {
		return nil, errs
	}
	return s, nil
}

func decodeJSON(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	if d.More() {
		return nil, fmt.Errorf("JSON の後ろに余計なものがあります")
	}
	return v, nil
}

type parser struct {
	catalog *op.Catalog
	errs    diag.List
}

// object はキーを読んだかを覚えながら JSON のオブジェクトを読む。
type object struct {
	p    *parser
	m    map[string]any
	path string
	used map[string]bool
}

func (p *parser) object(v any, path string) *object {
	m, ok := v.(map[string]any)
	if !ok {
		p.errs.Add(path, "オブジェクトではありません")
		return nil
	}
	return &object{p: p, m: m, path: path, used: map[string]bool{}}
}

func (o *object) at(key string) string { return diag.Pointer(o.path, key) }

func (o *object) get(key string, required bool) (any, bool) {
	o.used[key] = true
	v, ok := o.m[key]
	if !ok && required {
		o.p.errs.Add(o.path, "%s がありません", key)
	}
	return v, ok
}

func (o *object) str(key string, required bool) string {
	v, ok := o.get(key, required)
	if !ok {
		return ""
	}
	s, isStr := v.(string)
	if !isStr {
		o.p.errs.Add(o.at(key), "文字列ではありません")
	}
	return s
}

func (o *object) name(key string, required bool) string {
	s := o.str(key, required)
	if _, ok := o.m[key]; ok && !expr.IsName(s) {
		o.p.errs.Add(o.at(key), "名前は %s の形", expr.NamePattern)
	}
	return s
}

func (o *object) expr(key string, required bool) expr.Expr {
	v, ok := o.get(key, required)
	if !ok {
		return nil
	}
	e, errs := expr.Parse(v, o.at(key), expr.Options{})
	o.p.errs = append(o.p.errs, errs...)
	return e
}

func (o *object) steps(key string) []Step {
	v, ok := o.get(key, true)
	if !ok {
		return nil
	}
	return o.p.steps(v, o.at(key))
}

// oneOf は keys のうち書いてあるただ 1 つのキーを返す。ないか 2 つ以上なら誤りにして空を返す。
func (o *object) oneOf(keys ...string) string {
	var found []string
	for _, k := range keys {
		if _, ok := o.m[k]; ok {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		o.p.errs.Add(o.path, "%s のどれか 1 つのキーが要る", strings.Join(keys, "・"))
		return ""
	case 1:
		return found[0]
	}
	o.p.errs.Add(o.path, "%s は 1 つだけ書く", strings.Join(found, "・"))
	return ""
}

// done は読まなかったキーを誤りにする。
func (o *object) done() {
	for _, k := range sortedKeys(o.m) {
		if !o.used[k] {
			o.p.errs.Add(o.at(k), "知らないキーです")
		}
	}
}

func (p *parser) scenario(v any) *Scenario {
	o := p.object(v, "")
	if o == nil {
		return &Scenario{}
	}
	s := &Scenario{}
	if v, ok := o.get("origins", false); ok {
		items, isArray := v.([]any)
		if !isArray {
			p.errs.Add(o.at("origins"), "配列ではありません")
		}
		for i, item := range items {
			s.Origins = append(s.Origins, p.origin(item, diag.Pointer(o.at("origins"), i)))
		}
	}
	if lo := o.child("login", false); lo != nil {
		s.Login = &Login{When: lo.str("when", true), Call: lo.name("call", true)}
		if _, ok := lo.m["when"]; ok && s.Login.When == "" {
			p.errs.Add(lo.at("when"), "空にはできない")
		}
		lo.done()
	}
	p.procedure(o, &s.Procedure)
	if v, ok := o.get("functions", false); ok {
		fo := p.object(v, o.at("functions"))
		if fo != nil {
			s.Functions = map[string]*Procedure{}
			for _, name := range sortedKeys(fo.m) {
				fo.used[name] = true
				path := fo.at(name)
				if !expr.IsName(name) {
					p.errs.Add(path, "名前は %s の形", expr.NamePattern)
				}
				f := &Procedure{Path: path}
				if po := p.object(fo.m[name], path); po != nil {
					p.procedure(po, f)
					po.done()
				}
				s.Functions[name] = f
			}
		}
	}
	o.done()
	return s
}

func (p *parser) origin(v any, path string) string {
	s, ok := v.(string)
	if !ok {
		p.errs.Add(path, "文字列ではありません")
		return ""
	}
	o, err := origin.Of(s)
	if err != nil {
		p.errs.Add(path, "%v", err)
	}
	return o
}

func (p *parser) procedure(o *object, proc *Procedure) {
	proc.Path = o.path
	if v, ok := o.get("params", false); ok {
		po := p.object(v, o.at("params"))
		if po != nil {
			proc.Params = map[string]any{}
			proc.schemas = map[string]*schema.Schema{}
			for _, name := range sortedKeys(po.m) {
				po.used[name] = true
				path := po.at(name)
				if !expr.IsName(name) {
					p.errs.Add(path, "名前は %s の形", expr.NamePattern)
				}
				doc := po.m[name]
				proc.Params[name] = doc
				if errs := expr.CheckPlain(doc, path); len(errs) > 0 {
					p.errs = append(p.errs, errs...)
					continue
				}
				sch, err := schema.Compile(doc)
				if err != nil {
					p.errs.Add(path, "JSON Schema として読めません: %v", err)
					continue
				}
				proc.schemas[name] = sch
			}
		}
	}
	proc.Block = o.block()
}

func (p *parser) steps(v any, path string) []Step {
	items, ok := v.([]any)
	if !ok {
		p.errs.Add(path, "ステップの配列ではありません")
		return nil
	}
	steps := make([]Step, 0, len(items))
	for i, item := range items {
		if s := p.step(item, diag.Pointer(path, i)); s != nil {
			steps = append(steps, s)
		}
	}
	return steps
}

// kinds はステップの種類を決めるキー。
var kinds = []string{"op", "if", "foreach", "while", "wait", "call", "try", "fail"}

func (p *parser) step(v any, path string) Step {
	o := p.object(v, path)
	if o == nil {
		return nil
	}
	kind := o.oneOf(kinds...)
	if kind == "" {
		return nil
	}
	b := Base{ID: o.name("id", true), Path: path}
	var s Step
	switch kind {
	case "op":
		s = p.opStep(o, b)
	case "if":
		st := &IfStep{Base: b, If: o.expr("if", true)}
		if then := o.child("then", true); then != nil {
			st.Then = then.block()
			then.done()
		}
		if els := o.child("else", false); els != nil {
			e := els.block()
			st.Else = &e
			els.done()
		}
		s = st
	case "foreach":
		st := &ForeachStep{Base: b, Foreach: o.expr("foreach", true), As: o.name("as", true), Concurrency: 1}
		if v, ok := o.get("concurrency", false); ok {
			n, isNum := v.(float64)
			if !isNum || n != float64(int(n)) || n < 1 {
				p.errs.Add(o.at("concurrency"), "1 以上の整数")
			}
			st.Concurrency = int(n)
		}
		st.Block = o.block()
		s = st
	case "while":
		s = &WhileStep{
			Base: b, While: o.expr("while", true), State: o.expr("state", true),
			As: o.name("as", true), Steps: o.steps("steps"), Next: o.expr("next", true),
		}
	case "wait":
		text := o.str("wait", true)
		d, err := ParseDuration(text)
		if err != nil {
			p.errs.Add(o.at("wait"), "%v", err)
		}
		s = &WaitStep{Base: b, Wait: d}
	case "call":
		st := &CallStep{Base: b, Function: o.name("call", true), Args: expr.Object{}}
		if args := o.child("args", false); args != nil {
			for _, k := range sortedKeys(args.m) {
				st.Args[k] = args.expr(k, true)
			}
		}
		s = st
	case "try":
		s = &TryStep{Base: b, Block: Block{Steps: o.steps("try"), Output: o.expr("output", false)}}
	case "fail":
		s = &FailStep{Base: b, Fail: o.expr("fail", true)}
	}
	o.done()
	return s
}

// block は steps と output をブロックとして読む。
func (o *object) block() Block {
	return Block{Steps: o.steps("steps"), Output: o.expr("output", false)}
}

// child は key のオブジェクトを読む。なければ nil。
func (o *object) child(key string, required bool) *object {
	v, ok := o.get(key, required)
	if !ok {
		return nil
	}
	return o.p.object(v, o.at(key))
}

func (p *parser) opStep(o *object, b Base) Step {
	name := o.str("op", true)
	st := &OpStep{Base: b, Op: name, Args: expr.Object{}, Written: map[string]any{}}
	spec, ok := p.catalog.Spec(name)
	if !ok {
		p.errs.Add(o.at("op"), "op は %s のどれか", strings.Join(p.catalog.Names(), ", "))
		o.get("args", false)
		return st
	}
	st.Spec = spec
	args := o.child("args", false)
	if args == nil {
		args = &object{p: p, m: map[string]any{}, path: o.at("args"), used: map[string]bool{}}
	}
	for _, a := range spec.Args {
		v, ok := args.get(a.Name, !a.Optional)
		if !ok {
			continue
		}
		st.Written[a.Name] = v
		path := args.at(a.Name)
		switch a.Kind {
		case op.Expr:
			e, errs := expr.Parse(v, path, expr.Options{})
			p.errs = append(p.errs, errs...)
			st.Args[a.Name] = e
		case op.Literal:
			var errs diag.List
			if sch := a.Compiled(); sch != nil {
				errs = sch.Validate(v, path)
				p.errs = append(p.errs, errs...)
			}
			if len(errs) == 0 && a.Check != nil {
				if err := a.Check(v); err != nil {
					p.errs.Add(path, "%v", err)
				}
			}
			p.errs = append(p.errs, expr.CheckPlain(v, path)...)
			st.Args[a.Name] = expr.Literal{Value: v}
		case op.Fill:
			items, ok := v.([]any)
			if !ok {
				p.errs.Add(path, "配列ではありません")
				continue
			}
			fields := expr.Array{}
			for i, item := range items {
				fo := p.object(item, diag.Pointer(path, i))
				if fo == nil {
					continue
				}
				sel := fo.str("selector", true)
				if sel == "" {
					p.errs.Add(fo.at("selector"), "空です")
				}
				var value expr.Expr
				if v, ok := fo.get("value", true); ok {
					e, errs := expr.Parse(v, fo.at("value"), expr.Options{Secret: true})
					p.errs = append(p.errs, errs...)
					value = e
				}
				fo.done()
				fields = append(fields, expr.Object{"selector": expr.Literal{Value: sel}, "value": value})
			}
			st.Args[a.Name] = fields
		}
	}
	args.done()
	return st
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

package scenario

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
)

// NameRe はシナリオの名前の形。
var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Load は JSON をシナリオとして読み、スキーマでは表せない決まりも確かめる。
func Load(raw []byte, catalog op.Catalog) (*Scenario, error) {
	v, err := decodeJSON(raw)
	if err != nil {
		return nil, diag.List{{Message: "JSON として読めません: " + err.Error()}}
	}
	return LoadValue(v, catalog)
}

// LoadValue は JSON の値をシナリオとして読む。
func LoadValue(v any, catalog op.Catalog) (*Scenario, error) {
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
	catalog op.Catalog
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
	s.Name = o.str("name", true)
	if _, ok := o.m["name"]; ok && !NameRe.MatchString(s.Name) {
		p.errs.Add(o.at("name"), "名前は小文字・数字・ハイフン")
	}
	s.Schedule = o.str("schedule", false)
	if v, ok := o.get("origins", false); ok {
		items, isArray := v.([]any)
		if !isArray {
			p.errs.Add(o.at("origins"), "配列ではありません")
		}
		for i, item := range items {
			s.Origins = append(s.Origins, p.origin(item, diag.Pointer(o.at("origins"), i)))
		}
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
	origin, err := originOf(s)
	if err != nil {
		p.errs.Add(path, "%v", err)
	}
	return origin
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
	proc.Steps = o.steps("steps")
	proc.Output = o.expr("output", false)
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
	var found []string
	for _, k := range kinds {
		if _, ok := o.m[k]; ok {
			found = append(found, k)
		}
	}
	if len(found) != 1 {
		if len(found) == 0 {
			p.errs.Add(path, "ステップには %s のどれか 1 つのキーが要る", strings.Join(kinds, "・"))
		} else {
			p.errs.Add(path, "ステップの種類を決めるキー %s は 1 つだけ書く", strings.Join(found, "・"))
		}
		return nil
	}
	b := Base{ID: o.name("id", true), Path: path}
	var s Step
	switch found[0] {
	case "op":
		s = p.opStep(o, b)
	case "if":
		st := &IfStep{Base: b, If: o.expr("if", true)}
		st.Then = p.block(o, "then", true)
		if _, ok := o.m["else"]; ok {
			e := p.block(o, "else", false)
			st.Else = &e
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
		st.Steps = o.steps("steps")
		st.Output = o.expr("output", false)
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
		st := &CallStep{Base: b, Function: o.name("call", true), Args: map[string]expr.Expr{}}
		if v, ok := o.get("args", false); ok {
			if ao := p.object(v, o.at("args")); ao != nil {
				for _, k := range sortedKeys(ao.m) {
					st.Args[k] = ao.expr(k, true)
				}
			}
		}
		s = st
	case "try":
		s = &TryStep{Base: b, Try: o.steps("try"), Output: o.expr("output", false)}
	case "fail":
		s = &FailStep{Base: b, Fail: o.expr("fail", true)}
	}
	o.done()
	return s
}

func (p *parser) block(o *object, key string, required bool) Block {
	v, ok := o.get(key, required)
	if !ok {
		return Block{}
	}
	bo := p.object(v, o.at(key))
	if bo == nil {
		return Block{}
	}
	b := Block{Steps: bo.steps("steps"), Output: bo.expr("output", false)}
	bo.done()
	return b
}

func (p *parser) opStep(o *object, b Base) Step {
	name := o.str("op", true)
	st := &OpStep{Base: b, Op: name, Args: map[string]expr.Expr{}, Written: map[string]any{}}
	spec, ok := p.catalog[name]
	if !ok {
		p.errs.Add(o.at("op"), "op は %s のどれか", strings.Join(p.catalog.Names(), ", "))
		o.get("args", false)
		return st
	}
	st.Spec = spec
	var args *object
	if v, ok := o.get("args", false); ok {
		args = p.object(v, o.at("args"))
	}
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
			if sch := a.CompiledSchema(); sch != nil {
				p.errs = append(p.errs, sch.Validate(v, path)...)
			}
			p.errs = append(p.errs, expr.CheckPlain(v, path)...)
			st.Args[a.Name] = expr.Literal{Value: v}
		case op.Fill:
			fo := p.object(v, path)
			if fo == nil {
				continue
			}
			fields := expr.Object{}
			for _, k := range sortedKeys(fo.m) {
				e, errs := expr.Parse(fo.m[k], fo.at(k), expr.Options{Secret: true})
				p.errs = append(p.errs, errs...)
				fields[k] = e
			}
			st.Args[a.Name] = fields
		}
	}
	args.done()
	return st
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

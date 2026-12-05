package scenario

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/origin"
)

// Check はスキーマでは表せない決まりを確かめ、違反を返す。名前の重複、見えない名前の参照、
// 関数の呼び方の誤りと再帰、ログインのし直し方、ブラウザで開けるオリジン、並列の中のブラウザ操作。
func Check(s *Scenario) diag.List {
	var errs diag.List
	for _, p := range s.Procedures() {
		errs = append(errs, checkProcedure(p, s.Functions)...)
	}
	for _, name := range sortedKeys(s.Functions) {
		if reaches(s.Functions, name, name, map[string]bool{}) {
			errs.Add(s.Functions[name].Path, "関数は自分を呼べない(呼んだ先から呼び戻すのも同じ)")
		}
	}
	if len(errs) > 0 {
		// 再帰があると、以下の関数を辿る検査が終わらない
		return errs
	}
	errs = append(errs, checkLogin(s)...)
	return append(errs, checkBrowser(s)...)
}

// checkLogin は、ログインする関数があり、引数を取らず、ほかの場所から呼ばれないことを確かめる。
func checkLogin(s *Scenario) diag.List {
	var errs diag.List
	if s.Login == nil {
		return nil
	}
	f, ok := s.Functions[s.Login.Call]
	switch {
	case !ok:
		errs.Add("/login/call", "未定義の関数です: %s", s.Login.Call)
		return errs
	case len(f.Params) > 0:
		errs.Add("/login/call", "ログインする関数は引数を取れない")
	}
	for _, p := range s.Procedures() {
		Walk(p.Steps, func(step Step) {
			if c, ok := step.(*CallStep); ok && c.Function == s.Login.Call {
				errs.Add(diag.Pointer(c.Path, "call"), "ログインする関数は呼ばない。ログインのページが出たら自動で呼ぶ")
			}
		})
	}
	return errs
}

func checkProcedure(p *Procedure, functions map[string]*Procedure) diag.List {
	var errs diag.List
	all := map[string]bool{}
	Walk(p.Steps, func(s Step) { all[Info(s).ID] = true })
	declared := map[string]bool{}
	declare := func(name, path string) {
		if declared[name] {
			errs.Add(path, "名前 %s が重複しています", name)
		}
		declared[name] = true
	}
	reads := func(e expr.Expr, visible map[string]bool, path string) {
		if e == nil {
			return
		}
		for _, name := range expr.Refs(e) {
			if visible[name] {
				continue
			}
			if all[name] {
				errs.Add(path, "%s はここから見えない。内側のブロックの値は output・next で外へ渡す", name)
			} else {
				errs.Add(path, "未定義の名前です: %s", name)
			}
		}
	}
	for _, name := range sortedKeys(p.Params) {
		declare(name, diag.Pointer(p.Path, "params", name))
	}

	var walk func(steps []Step, visible map[string]bool)
	walk = func(steps []Step, visible map[string]bool) {
		for _, step := range steps {
			b := Info(step)
			declare(b.ID, diag.Pointer(b.Path, "id"))
			// 中のステップの名前は、ブロックの中と output・next からだけ見える
			block := func(steps []Step, inner map[string]bool, outputs ...expr.Expr) {
				scope := maps.Clone(inner)
				walk(steps, scope)
				for _, o := range outputs {
					reads(o, scope, b.Path)
				}
			}
			switch s := step.(type) {
			case *OpStep:
				for _, name := range sortedKeys(s.Args) {
					reads(s.Args[name], visible, diag.Pointer(b.Path, "args", name))
				}
			case *IfStep:
				reads(s.If, visible, diag.Pointer(b.Path, "if"))
				block(s.Then.Steps, visible, s.Then.Output)
				if s.Else != nil {
					block(s.Else.Steps, visible, s.Else.Output)
				}
			case *ForeachStep:
				reads(s.Foreach, visible, diag.Pointer(b.Path, "foreach"))
				declare(s.As, diag.Pointer(b.Path, "as"))
				inner := with(visible, s.As)
				block(s.Steps, inner, s.Output)
			case *WhileStep:
				reads(s.State, visible, diag.Pointer(b.Path, "state"))
				declare(s.As, diag.Pointer(b.Path, "as"))
				inner := with(visible, s.As)
				reads(s.While, inner, diag.Pointer(b.Path, "while"))
				block(s.Steps, inner, s.Next)
			case *CallStep:
				for _, name := range sortedKeys(s.Args) {
					reads(s.Args[name], visible, diag.Pointer(b.Path, "args", name))
				}
				if f, ok := functions[s.Function]; !ok {
					errs.Add(diag.Pointer(b.Path, "call"), "未定義の関数です: %s", s.Function)
				} else if msg := checkArgNames(f, s.Args); msg != "" {
					errs.Add(diag.Pointer(b.Path, "args"), "%s", msg)
				}
			case *TryStep:
				block(s.Steps, visible, s.Output)
			case *FailStep:
				reads(s.Fail, visible, diag.Pointer(b.Path, "fail"))
			}
			if HasOutput(step) {
				visible[b.ID] = true
			}
		}
	}
	visible := maps.Clone(declared)
	walk(p.Steps, visible)
	reads(p.Output, visible, diag.Pointer(p.Path, "output"))
	return errs
}

func with(m map[string]bool, name string) map[string]bool {
	out := maps.Clone(m)
	out[name] = true
	return out
}

// checkArgNames は、渡す引数の名前が params と合わなければ、その誤りを返す。
func checkArgNames[V any](p *Procedure, args map[string]V) string {
	want := strings.Join(sortedKeys(p.Params), ", ")
	got := strings.Join(sortedKeys(args), ", ")
	if want == got {
		return ""
	}
	if want == "" {
		want = "なし"
	}
	return fmt.Sprintf("引数は %s です", want)
}

// CheckParams はシナリオに渡す引数の値を params の JSON Schema で確かめる。path は values の位置。
func CheckParams(s *Scenario, values map[string]any, path string) diag.List {
	if msg := checkArgNames(&s.Procedure, values); msg != "" {
		return diag.List{{Path: path, Message: msg}}
	}
	var errs diag.List
	for _, name := range sortedKeys(values) {
		if sch := s.ParamSchema(name); sch != nil {
			errs = append(errs, sch.Validate(values[name], diag.Pointer(path, name))...)
		}
	}
	return errs
}

// reaches は関数 from から呼び出しを辿って to に着くか。
func reaches(functions map[string]*Procedure, from, to string, seen map[string]bool) bool {
	f, ok := functions[from]
	if !ok {
		return false
	}
	found := false
	Walk(f.Steps, func(s Step) {
		c, ok := s.(*CallStep)
		if !ok || found {
			return
		}
		if c.Function == to {
			found = true
		} else if !seen[c.Function] {
			seen[c.Function] = true
			found = reaches(functions, c.Function, to, seen)
		}
	})
	return found
}

// Browses は、呼んだ関数の中も含めて、ブラウザ操作があるか。関数は再帰しない前提。
func Browses(steps []Step, functions map[string]*Procedure) bool {
	found := false
	Walk(steps, func(s Step) {
		switch s := s.(type) {
		case *OpStep:
			found = found || (s.Spec != nil && s.Spec.Browser)
		case *CallStep:
			if f, ok := functions[s.Function]; ok {
				found = found || Browses(f.Steps, functions)
			}
		}
	})
	return found
}

func checkBrowser(s *Scenario) diag.List {
	var errs diag.List
	for _, p := range s.Procedures() {
		Walk(p.Steps, func(step Step) {
			b := Info(step)
			switch st := step.(type) {
			case *OpStep:
				if st.Spec == nil || !st.Spec.Browser {
					return
				}
				if len(s.Origins) == 0 {
					errs.Add(diag.Pointer(b.Path, "op"), "ブラウザ操作には origins が要る")
					return
				}
				if u, ok := st.Written[st.Spec.URL].(string); ok && st.Spec.URL != "" {
					if o, err := origin.Of(u); err == nil && !slices.Contains(s.Origins, o) {
						errs.Add(diag.Pointer(b.Path, "args", st.Spec.URL), "%s は origins の外です", u)
					}
				}
			case *ForeachStep:
				if st.Concurrency > 1 && Browses(st.Steps, s.Functions) {
					errs.Add(diag.Pointer(b.Path, "concurrency"), "concurrency が 2 以上の foreach の中ではブラウザを使えない")
				}
			}
		})
	}
	return errs
}

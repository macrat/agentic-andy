package scenario

import (
	"sort"

	"github.com/macrat/agentic-andy/internal/expr"
)

// Flow は、承認画面に出す、どの操作がどこへ、どこから来たデータを渡すか。
// 出どころは参照・関数・foreach・while・try を辿った推移的なもので、条件分岐や繰り返しの条件の出どころも含める。
// 出どころは `param:引数`・`secret:名前`・`操作名:ステップ` で表す。
type Flow struct {
	// Step は操作のステップ。関数の中なら `呼んだステップ.関数の中のステップ`。
	Step string `json:"step"`
	// Path はシナリオの中の操作のステップの位置。
	Path string   `json:"path"`
	To   string   `json:"to"`
	From []string `json:"from"`
}

type sources map[string]bool

func (s sources) union(others ...sources) sources {
	out := sources{}
	for _, set := range append([]sources{s}, others...) {
		for k := range set {
			out[k] = true
		}
	}
	return out
}

type env map[string]sources

func (e env) clone() env {
	out := make(env, len(e))
	for k, v := range e {
		out[k] = v
	}
	return out
}

// Flows はシナリオのデータの流れを返す。
func Flows(s *Scenario) []Flow {
	found := map[string]*Flow{}
	var order []string
	var walk func(steps []Step, e env, context sources, prefix string)
	walk = func(steps []Step, e env, context sources, prefix string) {
		from := func(e env, exprs ...expr.Expr) sources {
			out := context.union()
			for _, x := range exprs {
				if x == nil {
					continue
				}
				for _, name := range expr.Refs(x) {
					for src := range e[name] {
						out[src] = true
					}
				}
				for _, name := range expr.Secrets(x) {
					out["secret:"+name] = true
				}
			}
			return out
		}
		for _, step := range steps {
			b := Info(step)
			id := prefix + b.ID
			switch st := step.(type) {
			case *OpStep:
				args := make([]expr.Expr, 0, len(st.Args))
				for _, name := range sortedKeys(st.Args) {
					args = append(args, st.Args[name])
				}
				src := from(e, args...)
				to := st.Op
				if st.Spec != nil && st.Spec.Destination != nil {
					if d := st.Spec.Destination(st.Written); d != "" {
						to = d
					}
				}
				key := id + "\x00" + to
				f, ok := found[key]
				if !ok {
					f = &Flow{Step: id, Path: b.Path, To: to}
					found[key] = f
					order = append(order, key)
				}
				f.From = mergeSorted(f.From, src)
				out := src.union()
				out[st.Op+":"+id] = true
				e[b.ID] = out
			case *IfStep:
				c := from(e, st.If)
				outputs := c
				blocks := []Block{st.Then}
				if st.Else != nil {
					blocks = append(blocks, *st.Else)
				}
				for _, blk := range blocks {
					branch := e.clone()
					walk(blk.Steps, branch, c, prefix)
					outputs = outputs.union(from(branch, blk.Output))
				}
				e[b.ID] = outputs
			case *ForeachStep:
				items := from(e, st.Foreach)
				inner := e.clone()
				inner[st.As] = items
				walk(st.Steps, inner, items, prefix)
				e[b.ID] = from(inner, st.Output).union(items)
			case *WhileStep:
				// 状態の出どころが増えなくなるまで繰り返す
				state := from(e, st.State)
				for size := -1; size != len(state); {
					size = len(state)
					inner := e.clone()
					inner[st.As] = state
					c := from(inner, st.While).union(state)
					walk(st.Steps, inner, c, prefix)
					state = from(inner, st.Next).union(c)
				}
				e[b.ID] = state
			case *CallStep:
				f, ok := s.Functions[st.Function]
				if !ok {
					continue
				}
				inner := env{}
				for name, arg := range st.Args {
					inner[name] = from(e, arg)
				}
				walk(f.Steps, inner, context, id+".")
				e[b.ID] = from(inner, f.Output)
			case *TryStep:
				inner := e.clone()
				walk(st.Try, inner, context, prefix)
				// エラーメッセージには try の中で読んだどの値も入りうる
				out := from(inner, st.Output)
				Walk(st.Try, func(s Step) {
					if src, ok := inner[Info(s).ID]; ok {
						out = out.union(src)
					}
				})
				e[b.ID] = out
			}
		}
	}
	e := env{}
	for name := range s.Params {
		e[name] = sources{"param:" + name: true}
	}
	walk(s.Steps, e, sources{}, "")
	flows := make([]Flow, len(order))
	for i, key := range order {
		flows[i] = *found[key]
		if flows[i].From == nil {
			flows[i].From = []string{}
		}
	}
	return flows
}

func mergeSorted(list []string, add sources) []string {
	set := sources{}
	for _, s := range list {
		set[s] = true
	}
	for s := range add {
		set[s] = true
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

package scenario

import (
	"maps"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/expr"
)

// Flow は、承認画面に出す、どの操作がどこへ、どこから来たデータを渡すか。
// 出どころは参照・関数・foreach・while・try を辿った推移的なもので、条件分岐や繰り返しの条件の出どころも含める。
// 出どころは `param:引数`・`secret:名前`・`操作名:ステップ`・`watch:見張るフォルダ`・`file:作業フォルダのパス` で表す。
// 作業フォルダのファイルの中身を渡す引数(op.Arg.Reads)は、書いたままのパスなら `file:パス`、式なら `file:*` を足す。
type Flow struct {
	// Step は操作のステップ。関数の中なら `呼んだステップ.関数の中のステップ`、ログインし直す関数の中なら `login.ステップ`。
	Step string `json:"step"`
	// Path はシナリオの中の操作のステップの位置。
	Path string   `json:"path"`
	To   string   `json:"to"`
	From []string `json:"from"`
	// Trial なら、試しに動かすときも動かす。外に何も残さない操作(op.Spec.Traceless)か、読むための印を付けた呼び出しで、
	// 書いたままの値・引数・秘密情報・ブラウザで読んだもの以外を渡さないもの。関数の中なら、どこから呼んでもそうであること。
	Trial bool `json:"trial"`
}

// trialSafe は、出どころが書いたままの値・引数・秘密情報・ブラウザで読んだものだけかを返す。
func trialSafe(from sources) bool {
	for src := range from {
		kind, _, _ := strings.Cut(src, ":")
		if kind != "param" && kind != "secret" && !strings.HasPrefix(kind, "browser.") {
			return false
		}
	}
	return true
}

type sources map[string]bool

func (s sources) union(others ...sources) sources {
	out := maps.Clone(s)
	for _, set := range others {
		maps.Copy(out, set)
	}
	return out
}

type env map[string]sources

func (e env) clone() env { return maps.Clone(e) }

// Flows はシナリオのデータの流れを返す。origins は引数の名前ごとの出どころで、ない引数は `param:引数`。
func Flows(s *Scenario, origins map[string]string) []Flow {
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
				src := from(e, st.Args)
				for _, a := range st.Spec.Args {
					if v, ok := st.Written[a.Name]; ok && a.Reads {
						for _, p := range readPaths(v) {
							src["file:"+p] = true
						}
					}
				}
				to := st.Spec.To(st.Written)
				key := id + "\x00" + to
				trial := st.Spec.Traceless || st.Spec.Navigate != "" && st.Written[st.Spec.Navigate] == true && trialSafe(src)
				f, ok := found[key]
				if !ok {
					f = &Flow{Step: id, Path: b.Path, To: to, Trial: trial}
					found[key] = f
					order = append(order, key)
				}
				f.From = mergeSorted(f.From, src)
				f.Trial = f.Trial && trial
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
				walk(st.Steps, inner, context, prefix)
				// エラーメッセージには try の中で読んだどの値も入りうる
				out := from(inner, st.Output)
				Walk(st.Steps, func(s Step) {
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
		src, ok := origins[name]
		if !ok {
			src = "param:" + name
		}
		e[name] = sources{src: true}
	}
	walk(s.Steps, e, sources{}, "")
	if s.Login != nil {
		if f, ok := s.Functions[s.Login.Call]; ok {
			walk(f.Steps, env{}, sources{}, "login.")
		}
	}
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
	set := maps.Clone(add)
	for _, s := range list {
		set[s] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// readPaths は、ファイルを読む引数に書いた値のパス。書いたままの文字列でなければ * にする。
func readPaths(v any) []string {
	switch v := v.(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, x := range v {
			out = append(out, readPaths(x)...)
		}
		return out
	}
	return []string{"*"}
}

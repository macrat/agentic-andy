package scenario

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
)

// Value は静的チェックで扱う値。型と、値の元になったデータの出どころ(Sources)を持つ。
type Value struct {
	Type    *Type    `json:"type"`
	Sources []string `json:"sources,omitempty"`
}

func joinValues(a, b Value) Value {
	return Value{Type: Union(a.Type, b.Type), Sources: unionSources(a.Sources, b.Sources)}
}

func unionSources(a ...[]string) []string {
	var all []string
	for _, s := range a {
		all = append(all, s...)
	}
	if len(all) == 0 {
		return nil
	}
	return sortedSet(all)
}

// 出どころと送り先の名前。オリジン(https://example.com など)はそのまま使う。
const (
	SrcTrigger   = "trigger"  // 起動したきっかけ(監視フォルダのファイルなど)
	SrcStore     = "store"    // 全タスク共通のデータストア
	SrcArtifact  = "artifact" // アーティファクト
	DestStore    = "store"
	DestArtifact = "artifact"
	DestJev      = "jev"
	DestChat     = "chat" // アプリのチャット(外へは出ないので、承認で示す送り先にはしない。Report.Chat)
)

// SrcFolder は監視フォルダから受け取るファイルの出どころ。
func SrcFolder(path string) string { return "folder:" + path }

func DestLLM(conn string) string   { return "llm:" + conn }
func DestMCP(server string) string { return "mcp:" + server }
func SrcMCP(server string) string  { return "mcp:" + server }
func SrcLLM(conn string) string    { return "llm:" + conn }

// SrcSecret は秘密情報の値の出どころ。
func SrcSecret(origin, name string) string { return "secret:" + origin + " " + name }

// Report は静的チェックの結果。承認ではこれを利用者に示す。
type Report struct {
	Errors  []Problem   `json:"errors,omitempty"`
	Reads   []Read      `json:"reads"`
	Sends   []Send      `json:"sends"`
	Secrets []SecretUse `json:"secrets"`
	Limits  []LimitUse  `json:"limits"`
	Output  *Type       `json:"output"`
	// Chat は、アプリのチャットにメッセージを送るか。チャットは外へ出ないので Sends に入れず、承認でも示さないが、
	// 送り先を限ったシナリオ(LLM のツールや調査で試すもの)では、これで断る。
	Chat bool `json:"chat,omitempty"`
}

// Problem はエラー。Step はエラーのあるステップの id(シナリオ全体のエラーなら空)。
type Problem struct {
	Step    string `json:"step,omitempty"`
	Message string `json:"message"`
}

func (p Problem) Error() string {
	if p.Step == "" {
		return p.Message
	}
	return fmt.Sprintf("ステップ %s: %s", p.Step, p.Message)
}

// Read はどこからどんなデータを読むか。
type Read struct {
	Source string `json:"source"`
	Type   *Type  `json:"type"`
}

// Send はどこへどんなデータを送るか。Data の Sources で、送るデータの出どころが分かる。
type Send struct {
	Dest string  `json:"dest"`
	Data []Value `json:"data"`
}

type SecretUse struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
}

type LimitUse struct {
	Step string `json:"step"`
	Op   string `json:"op"`
	Max  int    `json:"max"`
	Per  string `json:"per"`
}

// OK はエラーがないかを返す。
func (r *Report) OK() bool { return len(r.Errors) == 0 }

// Err はエラーをまとめて 1 つの error にする。エラーがなければ nil。
func (r *Report) Err() error {
	if r.OK() {
		return nil
	}
	msgs := make([]string, len(r.Errors))
	for i, p := range r.Errors {
		msgs[i] = p.Error()
	}
	return fmt.Errorf("%s", strings.Join(msgs, "\n"))
}

// Signature は承認が要る変更かを比べるための値。読むもの、送り先と送るデータの組み合わせ、秘密情報、上限が同じなら同じになる。
func (r *Report) Signature() string {
	b, _ := json.Marshal(struct {
		R []Read
		S []Send
		X []SecretUse
		L []LimitUse
	}{r.Reads, r.Sends, r.Secrets, limitsWithoutStep(r.Limits)})
	return string(b)
}

func limitsWithoutStep(ls []LimitUse) []LimitUse {
	out := make([]LimitUse, len(ls))
	for i, l := range ls {
		out[i] = LimitUse{Op: l.Op, Max: l.Max, Per: l.Per}
	}
	sort.Slice(out, func(i, j int) bool { return fmt.Sprint(out[i]) < fmt.Sprint(out[j]) })
	return out
}

// OpSpec は操作の定義。静的チェックでの振る舞いを Analyze に書く。
type OpSpec struct {
	Name    string
	Summary string
	Doc     string
	Args    []ArgSpec
	// Output は結果の型(nil なら null)。Analyze が引数から型を決めるときは、その型をすべて含む型にする。
	Output *Type
	// OutputDoc は、結果の型が引数で決まるときの説明。
	OutputDoc string
	// Analyze は読むもの・送るものを記録し、結果の型を返す(nil なら Output)。
	Analyze func(c *OpCheck) *Type
}

type ArgSpec struct {
	Name     string
	Type     *Type
	Required bool
	// Literal なら args に固定の値で書かなければならない(送り先などを承認の時点で決めるため)。
	Literal bool
	Doc     string
}

func (o *OpSpec) Arg(name string) *ArgSpec {
	for i := range o.Args {
		if o.Args[i].Name == name {
			return &o.Args[i]
		}
	}
	return nil
}

// Catalog は名前で操作を引く。
type Catalog interface {
	Op(name string) *OpSpec
}

// CheckOptions は静的チェックの条件。
type CheckOptions struct {
	// Vars はシナリオの開始時にある変数。
	Vars map[string]Value
	// Files は、開始時に作業フォルダにあるファイルの出どころ(監視フォルダから受け取ったファイルなど)。
	Files []string
}

// TriggerVar は起動したきっかけを入れる変数の名前。
const TriggerVar = "trigger"

// Check はシナリオのエラーを探し、読むもの・送るものを洗い出す。
func Check(s *Scenario, cat Catalog, opts CheckOptions) *Report {
	c := &checker{s: s, cat: cat, opts: opts, report: &Report{}, reads: map[string]*Type{}, sends: map[string][]Value{},
		secrets: map[SecretUse]bool{}, exprs: map[string]compiled{}, calls: map[string]*assumption{}, limits: map[string]LimitUse{},
		yields: map[Problem]bool{}}
	c.structure()
	if !c.report.OK() {
		return c.finish()
	}
	st := &state{vars: map[string]Value{}, pools: map[string][]string{PoolFile: sortedSet(opts.Files)}}
	for k, v := range opts.Vars {
		st.vars[k] = v
	}
	fr := &frame{scope: c.mainScope()}
	st = c.block(s.Steps, st, fr)
	if s.Output != "" {
		if e := c.expr("", s.Output, fr.scope); e != nil {
			fr.ret = joinValues(fr.ret, c.eval("", e, st))
		}
	}
	if fr.ret.Type == nil {
		fr.ret = Value{Type: TNull}
	}
	c.report.Output = fr.ret.Type
	return c.finish()
}

type checker struct {
	s       *Scenario
	cat     Catalog
	opts    CheckOptions
	report  *Report
	reads   map[string]*Type
	sends   map[string][]Value
	secrets map[SecretUse]bool
	exprs   map[string]compiled
	// calls は調べている途中の関数についての仮定。
	calls  map[string]*assumption
	limits map[string]LimitUse
	// deferred は、繰り返しと関数の型が固まるまで出すのを待つエラー(途中の型から出たエラーかもしれないため)。
	// fixing は、型が固まるまで調べ直している繰り返しと関数の数。
	deferred []Problem
	fixing   int
	// widening は、型が決まらずに変数の型を不定にして調べている繰り返しと関数の数(そのあいだは、不定の型から
	// 値を返したことにしない。不定にしたことで、値を返さない式を見逃さないため)。
	widening int
	// nevers は値を返さなかった式(ステップと式)、yields は値を返したことがある式。関数は呼び出しごとの引数の型で
	// 調べるので、型で分けた分岐の中の式は、ある呼び出しでは値を返さなくてもよい。どの呼び出しでも返さなければエラーにする。
	nevers []Problem
	yields map[Problem]bool
	// idle は、いつも空の配列を繰り返すので実行しない中を調べている数(そのあいだは、値を返さない式をエラーにしない)。
	idle int
}

type state struct {
	vars map[string]Value
	// pools は操作ごとに持つ出どころなどの集まり(作業フォルダのファイル、ブラウザで行き来できるオリジンなど)。
	// 分岐の合流では和集合をとる。
	pools map[string][]string
}

func (s *state) clone() *state {
	n := &state{vars: make(map[string]Value, len(s.vars)), pools: make(map[string][]string, len(s.pools))}
	maps.Copy(n.vars, s.vars)
	maps.Copy(n.pools, s.pools)
	return n
}

func join(a, b *state) *state {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	n := a.clone()
	for k, v := range b.vars {
		if w, ok := n.vars[k]; ok {
			n.vars[k] = joinValues(w, v)
		} else {
			n.vars[k] = joinValues(v, Value{Type: TNull})
		}
	}
	for k, w := range n.vars {
		if _, ok := b.vars[k]; !ok {
			n.vars[k] = joinValues(w, Value{Type: TNull})
		}
	}
	for k, v := range b.pools {
		n.pools[k] = unionSources(n.pools[k], v)
	}
	return n
}

func (s *state) equal(o *state) bool {
	a, _ := json.Marshal([]any{s.vars, s.pools})
	b, _ := json.Marshal([]any{o.vars, o.pools})
	return string(a) == string(b)
}

type frame struct {
	scope []string
	ret   Value
}

// errorf はエラーを記録する。繰り返しや再帰で同じステップを何度も調べるので、同じエラーは 1 つにまとめる。
func (c *checker) errorf(step, format string, args ...any) {
	p := Problem{Step: step, Message: fmt.Sprintf(format, args...)}
	if c.fixing > 0 {
		c.deferred = append(c.deferred, p)
		return
	}
	c.report.add(p)
}

// add はエラーを 1 つ足す。同じエラーは 1 つにまとめる。
func (r *Report) add(p Problem) {
	if !slices.Contains(r.Errors, p) {
		r.Errors = append(r.Errors, p)
	}
}

// structure は値の流れに関係しない形のエラーを探す。
func (c *checker) structure() {
	s := c.s
	if s.Steps == nil {
		c.errorf("", "steps がありません")
	}
	ids := map[string]bool{}
	inLoop := map[*Step]bool{}
	var mark func([]*Step, bool)
	mark = func(steps []*Step, loop bool) {
		for _, st := range steps {
			inLoop[st] = loop
			mark(st.Then, loop)
			mark(st.Else, loop)
			mark(st.Do, true)
		}
	}
	mark(s.Steps, false)
	for _, f := range s.Functions {
		mark(f.Steps, false)
	}
	for name, f := range s.Functions {
		if !ValidIdent(name) {
			c.errorf("", "関数名 %q は使えません(英数字と _ だけ)", name)
		}
		if f == nil {
			c.errorf("", "関数 %s の中身がありません", name)
			continue
		}
		for _, p := range f.Params {
			if !ValidIdent(p) {
				c.errorf("", "関数 %s の引数名 %q は使えません", name, p)
			}
		}
	}
	for name, m := range s.MCP {
		switch {
		case m == nil || (len(m.Command) == 0) == (m.URL == ""):
			c.errorf("", "MCP サーバー %s には command か url のどちらか一方を書いてください", name)
		case m.URL != "":
			if _, err := OriginOf(m.URL); err != nil {
				c.errorf("", "MCP サーバー %s の url: %v", name, err)
			}
		case m.Secret != "":
			c.errorf("", "MCP サーバー %s: 秘密情報は url のサーバーにだけ渡せます", name)
		}
	}
	s.Walk(func(st *Step, b Block) {
		if st == nil {
			c.errorf("", "%s に空のステップがあります", b.Ref())
			return
		}
		if !ValidIdent(st.ID) {
			c.errorf(st.ID, "ステップの id %q は使えません(英数字と _ だけで、必ず付けます)", st.ID)
		} else if ids[st.ID] {
			c.errorf(st.ID, "ステップの id %s が重複しています", st.ID)
		}
		ids[st.ID] = true
		kind := st.Kind()
		if kind == "" {
			c.errorf(st.ID, "ステップは set・if・for・while・break・call・op・return・fail のどれか 1 つだけを書きます")
			return
		}
		bad := func(field string, present bool) {
			if present {
				c.errorf(st.ID, "%s のステップに %s は書けません", kind, field)
			}
		}
		bad("then/else", kind != KindIf && (st.Then != nil || st.Else != nil))
		bad("do", kind != KindFor && kind != KindWhile && st.Do != nil)
		bad("in", kind != KindFor && st.In != "")
		bad("args", kind != KindOp && st.Args != nil)
		bad("with", kind != KindOp && kind != KindCall && st.With != nil)
		bad("as", kind != KindOp && kind != KindCall && st.As != "")
		bad("limit", kind != KindOp && st.Limit != nil)
		if st.As != "" && !ValidIdent(st.As) {
			c.errorf(st.ID, "変数名 %q は使えません", st.As)
		}
		switch kind {
		case KindSet:
			if len(st.Set) == 0 {
				c.errorf(st.ID, "set に代入する変数がありません")
			}
			for k := range st.Set {
				if !ValidIdent(k) {
					c.errorf(st.ID, "変数名 %q は使えません", k)
				}
			}
		case KindFor:
			if !ValidIdent(st.For) {
				c.errorf(st.ID, "変数名 %q は使えません", st.For)
			}
			if st.In == "" {
				c.errorf(st.ID, "for には in が要ります")
			}
		case KindBreak:
			if !inLoop[st] {
				c.errorf(st.ID, "break は for か while の中にだけ書けます")
			}
		case KindCall:
			f, ok := s.Functions[st.Call]
			if !ok || f == nil {
				c.errorf(st.ID, "関数 %s がありません", st.Call)
				break
			}
			for k := range st.With {
				if !slices.Contains(f.Params, k) {
					c.errorf(st.ID, "関数 %s に引数 %s はありません", st.Call, k)
				}
			}
		case KindOp:
			c.structureOp(st)
		}
	})
}

func (c *checker) structureOp(st *Step) {
	spec := c.cat.Op(st.Op)
	if spec == nil {
		c.errorf(st.ID, "操作 %s はありません", st.Op)
		return
	}
	for k := range st.Args {
		if spec.Arg(k) == nil {
			c.errorf(st.ID, "操作 %s に引数 %s はありません", st.Op, k)
		}
		if _, ok := st.With[k]; ok {
			c.errorf(st.ID, "引数 %s を args と with の両方に書いています", k)
		}
	}
	for k := range st.With {
		a := spec.Arg(k)
		switch {
		case a == nil:
			c.errorf(st.ID, "操作 %s に引数 %s はありません", st.Op, k)
		case a.Literal:
			c.errorf(st.ID, "引数 %s は送り先などを承認の時点で決めるため、args に固定の値で書いてください", k)
		}
	}
	for _, a := range spec.Args {
		_, inArgs := st.Args[a.Name]
		_, inWith := st.With[a.Name]
		if a.Required && !inArgs && !inWith {
			c.errorf(st.ID, "操作 %s には引数 %s が要ります", st.Op, a.Name)
		}
		if inArgs && a.Type != nil && !a.Type.accepts(TypeOf(st.Args[a.Name])) {
			c.errorf(st.ID, "引数 %s は %s でなければなりません", a.Name, a.Type)
		}
	}
	if l := st.Limit; l != nil {
		if l.Max <= 0 {
			c.errorf(st.ID, "limit.max は 1 以上にしてください")
		}
		if _, ok := LimitWindows[l.Per]; !ok {
			c.errorf(st.ID, "limit.per は hour・day・week のどれかです")
		}
	}
}

// accepts は、値の型 v を引数の型 t として受け取れるかを返す。
func (t *Type) accepts(v *Type) bool {
	if t.Unknown || v.Unknown {
		return true
	}
	return v.Kinds&^t.Kinds == 0
}

func (c *checker) mainScope() []string { return MainScope(c.s, sortedKeys(c.opts.Vars)) }

// MainScope は本体から見える変数の名前。extra は開始時にある変数。
func MainScope(s *Scenario, extra []string) []string {
	names := append([]string{TriggerVar}, extra...)
	return sortedSet(append(names, assigned(s.Steps)...))
}

// FuncScope は関数の中から見える変数の名前。
func FuncScope(f *Function) []string {
	return sortedSet(append(slices.Clone(f.Params), assigned(f.Steps)...))
}

func assigned(steps []*Step) []string {
	var names []string
	var walk func([]*Step)
	walk = func(steps []*Step) {
		for _, st := range steps {
			for k := range st.Set {
				names = append(names, k)
			}
			if st.For != "" {
				names = append(names, st.For)
			}
			if st.As != "" {
				names = append(names, st.As)
			}
			walk(st.Then)
			walk(st.Else)
			walk(st.Do)
		}
	}
	walk(steps)
	return names
}

// expr は式をコンパイルし、エラーなら記録して nil を返す。
func (c *checker) expr(step, src string, scope []string) *Expr {
	key := strings.Join(scope, ",") + "\x00" + src
	r, ok := c.exprs[key]
	if !ok {
		r.e, r.err = CompileExpr(src, scope)
		c.exprs[key] = r
	}
	if r.err != nil {
		// 書き方のエラーは型によらないので、型が固まるのを待たずに出す。同じ式を書いたステップごとに出す。
		c.report.add(Problem{Step: step, Message: r.err.Error()})
	}
	return r.e
}

// compiled は、コンパイルした式とそのエラー。
type compiled struct {
	e   *Expr
	err error
}

// eval は式の型と出どころ。値を 1 つも返さない式(いつも失敗する式)はエラーにする。
func (c *checker) eval(step string, e *Expr, st *state) Value {
	env := map[string]*Type{}
	var srcs []string
	for _, name := range e.vars {
		v, ok := st.vars[name]
		if !ok {
			env[name] = TNull
			continue
		}
		env[name] = v.Type
	}
	for _, name := range e.Refs {
		srcs = unionSources(srcs, st.vars[name].Sources)
	}
	t := e.Infer(env)
	key := Problem{Step: step, Message: e.Src}
	if t.Unknown && c.widening == 0 || t.Kinds != 0 {
		c.yields[key] = true
	} else if c.idle == 0 && !slices.Contains(c.nevers, key) {
		c.nevers = append(c.nevers, key)
	}
	return Value{Type: t, Sources: srcs}
}

const maxLoopPasses = 12

func (c *checker) block(steps []*Step, st *state, fr *frame) *state {
	for _, s := range steps {
		st = c.step(s, st, fr)
	}
	return st
}

func (c *checker) step(s *Step, st *state, fr *frame) *state {
	switch s.Kind() {
	case KindSet:
		n := st.clone()
		for _, k := range sortedKeys(s.Set) {
			if e := c.expr(s.ID, s.Set[k], fr.scope); e != nil {
				n.vars[k] = c.eval(s.ID, e, st)
			}
		}
		return n
	case KindIf:
		if e := c.expr(s.ID, *s.If, fr.scope); e != nil {
			cond := c.eval(s.ID, e, st)
			// 分岐の条件に使った値は、どちらの枝で送るデータにも影響する。
			st = taintAll(st, cond.Sources)
		}
		return join(c.block(s.Then, st.clone(), fr), c.block(s.Else, st.clone(), fr))
	case KindFor:
		var item Value
		idle := false
		if e := c.expr(s.ID, s.In, fr.scope); e != nil {
			list := c.eval(s.ID, e, st)
			if !list.Type.Unknown && list.Type.Kinds&^(KArray|KNull) != 0 {
				c.errorf(s.ID, "for の in は配列でなければなりません(今は %s)", list.Type)
			}
			item = Value{Type: list.Type.Index(), Sources: list.Sources}
			if !list.Type.Unknown && list.Type.Kinds&KArray != 0 && list.Type.Elem != nil {
				item.Type = list.Type.Elem
			}
			// いつも空の配列か null なら、中は実行しない。
			idle = !list.Type.Unknown && (list.Type.Kinds&KArray == 0 || list.Type.Elem == nil ||
				!list.Type.Elem.Unknown && list.Type.Elem.Kinds == 0)
		}
		if idle {
			c.idle++
			defer func() { c.idle-- }()
		}
		return c.loop(s, st, fr, func(in *state) *state {
			in = in.clone()
			in.vars[s.For] = item
			return in
		})
	case KindWhile:
		return c.loop(s, st, fr, func(in *state) *state {
			if e := c.expr(s.ID, *s.While, fr.scope); e != nil {
				return taintAll(in, c.eval(s.ID, e, in).Sources)
			}
			return in
		})
	case KindBreak:
		return st
	case KindCall:
		return c.call(s, st, fr)
	case KindOp:
		return c.op(s, st, fr)
	case KindReturn:
		if e := c.expr(s.ID, *s.Return, fr.scope); e != nil {
			fr.ret = joinValues(fr.ret, c.eval(s.ID, e, st))
		}
		return st
	case KindFail:
		c.expr(s.ID, *s.Fail, fr.scope)
		return st
	}
	return st
}

// taintAll は、条件に使ったデータの出どころを、以後のすべての変数に足す。
// 分岐や繰り返しの条件を通して、送るデータに間接的に影響するため。
func taintAll(st *state, sources []string) *state {
	if len(sources) == 0 {
		return st
	}
	n := st.clone()
	for k, v := range n.vars {
		n.vars[k] = Value{Type: v.Type, Sources: unionSources(v.Sources, sources)}
	}
	n.vars["\x00cond"] = joinValues(n.vars["\x00cond"], Value{Type: TNull, Sources: sources})
	return n
}

func (c *checker) loop(s *Step, st *state, fr *frame, enter func(*state) *state) *state {
	c.fixing++
	defer c.settled()
	p := c.passes()
	defer p.end()
	cur := st
	for pass := 0; ; pass++ {
		widen := p.next(pass)
		if widen {
			cur = withUnknownTypes(cur)
		}
		next := join(cur, c.block(s.Do, enter(cur), fr))
		if widen {
			next = withUnknownTypes(next)
		}
		if next.equal(cur) {
			p.settle()
			return next
		}
		cur = next
	}
}

// passes は、繰り返しか再帰の関数を、型が固まるまで調べ直す回を数える。
type passes struct {
	c       *checker
	mark    int       // この繰り返しか関数の前に待っていたエラーの数
	widened bool      // 型を不定にして調べているか
	kept    []Problem // 型を不定にする前の最後の回のエラー
}

func (c *checker) passes() *passes { return &passes{c: c, mark: len(c.deferred)} }

// next は調べ直す回の始めに呼び、前の回のエラーを捨てて、型を不定にして調べる回かを返す。
// 不定にすると型のエラーが出なくなるので、不定にする前の最後の回のエラーは残す。
func (p *passes) next(pass int) bool {
	c := p.c
	if pass == maxLoopPasses {
		p.kept, p.widened = slices.Clone(c.deferred[p.mark:]), true
		c.widening++
	}
	c.deferred = c.deferred[:p.mark]
	return p.widened
}

// settle は型が固まったときに呼び、残したエラーを戻す。
func (p *passes) settle() { p.c.deferred = append(p.c.deferred, p.kept...) }

// end は、型を不定にして調べたなら、その数を戻す。
func (p *passes) end() {
	if p.widened {
		p.c.widening--
	}
}

// settled は、繰り返しか関数の型が固まったときに呼ぶ。すべて固まったら、待っていたエラーを出す。
func (c *checker) settled() {
	c.fixing--
	if c.fixing == 0 {
		deferred := c.deferred
		c.deferred = nil
		for _, p := range deferred {
			c.errorf(p.Step, "%s", p.Message)
		}
	}
}

// withUnknownTypes は、変数の型をすべて不定にした状態。繰り返しや再帰で型が決まらないときの最後の手段で、
// 出どころは残すので、そのあとも出どころが収束するまで調べ続けられる。
func withUnknownTypes(st *state) *state {
	n := st.clone()
	for k, v := range n.vars {
		n.vars[k] = Value{Type: TUnknown, Sources: v.Sources}
	}
	return n
}

// callResult は関数の戻り値と、呼んだあとの状態を求める。再帰する関数は、
// 再帰呼び出しに渡す引数と戻り値と集まり(pools)が収束するまで調べ直す。再帰呼び出しの中では、
// 仮定している戻り値と、関数を終えたときの集まりを返す。
func (c *checker) callResult(name string, f *Function, inner *state) (Value, *state) {
	if a, ok := c.calls[name]; ok {
		a.recursed = true
		a.args = join(a.args, inner)
		return a.ret, join(inner, &state{pools: a.pools})
	}
	defer delete(c.calls, name)
	a := &assumption{ret: Value{Type: never}}
	c.calls[name] = a
	c.fixing++
	defer c.settled()
	p := c.passes()
	defer p.end()
	for pass := 0; ; pass++ {
		widen := p.next(pass)
		args := join(inner, a.args)
		if widen {
			args = withUnknownTypes(args)
			a.ret.Type = TUnknown
		}
		prev, prevPools := a.ret, a.pools
		ffr := &frame{scope: FuncScope(f)}
		out := c.block(f.Steps, args, ffr)
		if ffr.ret.Type == nil {
			ffr.ret = Value{Type: TNull}
		}
		a.ret = joinValues(a.ret, ffr.ret)
		if out != nil {
			a.pools = join(&state{pools: a.pools}, &state{pools: out.pools}).pools
		}
		next := join(inner, a.args)
		if widen {
			next = withUnknownTypes(next)
		}
		// 再帰しなければ、仮定を使っていないので 1 回で決まる。
		if !a.recursed || a.ret.Type.String() == prev.Type.String() && slices.Equal(a.ret.Sources, prev.Sources) && next.equal(args) &&
			maps.EqualFunc(a.pools, prevPools, slices.Equal) {
			p.settle()
			return a.ret, out
		}
	}
}

// assumption は、調べている途中の関数について仮定している戻り値と、再帰呼び出しに渡された引数。
type assumption struct {
	ret  Value
	args *state
	// recursed は、調べている間に再帰して仮定を使ったか。
	recursed bool
	// pools は関数を終えたときの集まり(作業フォルダのファイルなど)。再帰した呼び出しの結果に使う。
	pools map[string][]string
}

func (c *checker) call(s *Step, st *state, fr *frame) *state {
	f := c.s.Functions[s.Call]
	inner := &state{vars: map[string]Value{}, pools: st.pools}
	for _, p := range f.Params {
		inner.vars[p] = Value{Type: TNull}
	}
	for _, k := range sortedKeys(s.With) {
		if e := c.expr(s.ID, s.With[k], fr.scope); e != nil {
			inner.vars[k] = c.eval(s.ID, e, st)
		}
	}
	if cond, ok := st.vars["\x00cond"]; ok {
		inner = taintAll(inner, cond.Sources)
	}
	ret, out := c.callResult(s.Call, f, inner)
	if out != nil {
		st = st.clone()
		st.pools = out.pools
	}
	if s.As != "" {
		st = st.clone()
		st.vars[s.As] = ret
	}
	return st
}

func (c *checker) op(s *Step, st *state, fr *frame) *state {
	spec := c.cat.Op(s.Op)
	oc := &OpCheck{c: c, step: s, spec: spec, st: st.clone(), args: map[string]Value{}}
	for k, v := range s.Args {
		oc.args[k] = Value{Type: TypeOf(v)}
	}
	for _, k := range sortedKeys(s.With) {
		if e := c.expr(s.ID, s.With[k], fr.scope); e != nil {
			v := c.eval(s.ID, e, st)
			if a := spec.Arg(k); a != nil && a.Type != nil && !a.Type.accepts(v.Type) {
				c.errorf(s.ID, "引数 %s は %s でなければなりませんが、式の型は %s です", k, a.Type, v.Type)
			}
			oc.args[k] = v
		}
	}
	if cond, ok := st.vars["\x00cond"]; ok {
		oc.cond = cond.Sources
	}
	out := spec.Output
	if out == nil {
		out = TNull
	}
	if spec.Analyze != nil {
		if t := spec.Analyze(oc); t != nil {
			if !out.accepts(t) {
				c.errorf(s.ID, "操作 %s の結果の型 %s が、定義の型 %s に入りません(Agentic Andy の不具合です)", s.Op, t, out)
			}
			out = t
		}
	}
	if s.Limit != nil {
		c.limits[s.ID] = LimitUse{Step: s.ID, Op: s.Op, Max: s.Limit.Max, Per: s.Limit.Per}
	}
	n := oc.st
	if s.As != "" {
		n.vars[s.As] = Value{Type: out, Sources: unionSources(oc.outSources, oc.cond)}
	}
	return n
}

// OpCheck は、操作の静的チェックで使える情報と記録の手段。
type OpCheck struct {
	c          *checker
	step       *Step
	spec       *OpSpec
	st         *state
	args       map[string]Value
	cond       []string
	outSources []string
}

// Lit は args に固定で書いた値。なければ nil。
func (o *OpCheck) Lit(name string) any { return o.step.Args[name] }

// LitString は args に固定で書いた文字列。
func (o *OpCheck) LitString(name string) (string, bool) {
	s, ok := o.step.Args[name].(string)
	return s, ok
}

// IsLit は引数を固定の値で書いたかを返す。
func (o *OpCheck) IsLit(name string) bool {
	_, ok := o.step.Args[name]
	return ok
}

// Has は引数があるかを返す。
func (o *OpCheck) Has(name string) bool {
	_, ok := o.args[name]
	return ok
}

// Arg は引数の値。条件分岐による間接的な影響も含める。
func (o *OpCheck) Arg(name string) Value {
	v, ok := o.args[name]
	if !ok {
		return Value{Type: TNull, Sources: o.cond}
	}
	return Value{Type: v.Type, Sources: unionSources(v.Sources, o.cond)}
}

// Args はすべての引数の値をまとめたもの。
func (o *OpCheck) Args(names ...string) Value {
	var v Value
	for _, n := range names {
		if o.Has(n) {
			v = joinValues(v, o.Arg(n))
		}
	}
	if v.Type == nil {
		v.Type = TNull
	}
	v.Sources = unionSources(v.Sources, o.cond)
	return v
}

// Errorf はエラーを記録する。
func (o *OpCheck) Errorf(format string, args ...any) { o.c.errorf(o.step.ID, format, args...) }

// Read は読むものを記録し、結果の値の出どころに加える。
func (o *OpCheck) Read(source string, t *Type) {
	o.c.reads[source] = Union(o.c.reads[source], t)
	o.outSources = unionSources(o.outSources, []string{source})
}

// From は結果の値の出どころに、記録しない出どころを足す(作業フォルダのファイルなど)。
func (o *OpCheck) From(sources ...string) { o.outSources = unionSources(o.outSources, sources) }

// Send は送るものを記録する。
func (o *OpCheck) Send(dest string, data ...Value) {
	if len(data) == 0 {
		data = []Value{{Type: TNull}}
	}
	for _, d := range data {
		d.Sources = unionSources(d.Sources, o.cond)
		o.c.sends[dest] = append(o.c.sends[dest], d)
	}
}

// Chat は、アプリのチャットにメッセージを送ることを記録する。
func (o *OpCheck) Chat() { o.c.report.Chat = true }

// Secret は秘密情報を使うことを記録する。
func (o *OpCheck) Secret(origin, name string) {
	o.c.secrets[SecretUse{Origin: origin, Name: name}] = true
}

// Pool は、操作が持つ集まり(作業フォルダのファイルに書き込まれたデータの出どころなど)。なければ nil。
func (o *OpCheck) Pool(name string) []string { return o.st.pools[name] }

// SetPool は Pool を置き換える。
func (o *OpCheck) SetPool(name string, values []string) { o.st.pools[name] = sortedSet(values) }

// AddPool は Pool に出どころを足す。
func (o *OpCheck) AddPool(name string, sources []string) {
	o.st.pools[name] = unionSources(o.st.pools[name], sources, o.cond)
}

// MCP はシナリオで定義した MCP サーバー。
func (o *OpCheck) MCP(name string) *MCPServer { return o.c.s.MCP[name] }

// ProblemReport は、静的チェックまで進めなかったときの、エラーだけの結果。
func ProblemReport(p ...Problem) *Report {
	return (&Report{Errors: p}).normalize()
}

func (c *checker) finish() *Report {
	for _, p := range c.nevers {
		if !c.yields[p] {
			c.errorf(p.Step, "式 %s は値を返しません(実行するといつも失敗します)", p.Message)
		}
	}
	r := c.report
	for _, k := range sortedKeys(c.reads) {
		r.Reads = append(r.Reads, Read{Source: k, Type: c.reads[k]})
	}
	for _, k := range sortedKeys(c.sends) {
		r.Sends = append(r.Sends, Send{Dest: k, Data: mergeData(c.sends[k])})
	}
	for u := range c.secrets {
		r.Secrets = append(r.Secrets, u)
	}
	sort.Slice(r.Secrets, func(i, j int) bool {
		return r.Secrets[i].Origin+"\x00"+r.Secrets[i].Name < r.Secrets[j].Origin+"\x00"+r.Secrets[j].Name
	})
	for _, k := range sortedKeys(c.limits) {
		r.Limits = append(r.Limits, c.limits[k])
	}
	return r.normalize()
}

// normalize は空の一覧を nil でなく空の配列にし(JSON で null にしないため)、出力の型がなければ null にする。
func (r *Report) normalize() *Report {
	if r.Reads == nil {
		r.Reads = []Read{}
	}
	if r.Sends == nil {
		r.Sends = []Send{}
	}
	if r.Secrets == nil {
		r.Secrets = []SecretUse{}
	}
	if r.Limits == nil {
		r.Limits = []LimitUse{}
	}
	if r.Output == nil {
		r.Output = TNull
	}
	return r
}

// mergeData は同じ出どころの組み合わせのデータを 1 つにまとめる。
func mergeData(vs []Value) []Value {
	m := map[string]Value{}
	for _, v := range vs {
		k := strings.Join(v.Sources, "\x00")
		if w, ok := m[k]; ok {
			m[k] = joinValues(w, v)
		} else {
			m[k] = v
		}
	}
	out := make([]Value, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, m[k])
	}
	return out
}

// PoolFile は作業フォルダのファイルに書き込まれたデータの出どころを集める Pool の名前。
const PoolFile = "file"

// LimitWindows は limit.per の値と、その長さ(秒)。
var LimitWindows = map[string]int64{"hour": 3600, "day": 86400, "week": 7 * 86400}

// LimitLabels は limit.per の値の表示。
var LimitLabels = map[string]string{"hour": "1 時間", "day": "1 日", "week": "1 週間"}

// MatchDest は送り先 dest が、許された送り先 pattern に当てはまるかを返す。* はオリジンの一部に当てはまる。
func MatchDest(pattern, dest string) bool {
	ok, err := path.Match(pattern, dest)
	return err == nil && ok
}

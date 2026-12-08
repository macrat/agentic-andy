// Package engine はシナリオを実行する。
//
// 実行の状態(State)はステップの区切りごとに保存し、止まった所から再開できる。
// ステップの位置はステップの id で持ち、直したシナリオに切り替えるときは State.Rebase で同じ所に移す。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/text"
)

// State は再開に必要な実行の状態。JSON で保存する。
type State struct {
	Frames []*Frame `json:"frames"`
	// Pending は、送信している途中のステップの id。送信の途中で止まったか、送ったあとで失敗すると残り、
	// 再開したときは送信済みとみなして先へ進む(二重に送らないため)。
	Pending string `json:"pending,omitempty"`
	// Counted は、Pending のステップを上限の回数にもう数えたか、数えるよう Uncounted に入れたか(再開で二度数えないため)。
	Counted bool `json:"counted,omitempty"`
	// Sending は、Pending のステップが LLM のツールとして実行しているシナリオの中で、送っている途中のステップ。
	Sending *Uncounted `json:"sending,omitempty"`
	// Uncounted は、上限の回数にまだ数えていないもの(再開で数える)。実行したのに記録を残せなかったものと、
	// 送信の途中で止まったステップ。
	Uncounted []Uncounted `json:"uncountedOps,omitempty"`
}

// Uncounted は、上限の回数に数えられなかった 1 回の実行。Step は LLM のツールのシナリオなら呼んだステップの id を
// 前に付けた id で、直したシナリオでステップがなくなっていても数えられるよう、操作の名前も持つ。
type Uncounted struct {
	Step string `json:"step"`
	Op   string `json:"op"`
}

type Frame struct {
	Func    string         `json:"func,omitempty"`
	Vars    map[string]any `json:"vars"`
	As      string         `json:"as,omitempty"`
	Cursors []*Cursor      `json:"cursors"`
}

// Cursor はステップの列の中の位置。Next は次に実行するステップの id で、空なら列の終わり。
type Cursor struct {
	Block string `json:"block"`
	Next  string `json:"next"`
	Loop  *Loop  `json:"loop,omitempty"`
}

type Loop struct {
	Step  string `json:"step"`
	Items []any  `json:"items,omitempty"`
	Pos   int    `json:"pos,omitempty"`
}

// NewState はシナリオの最初から始める状態を作る。
func NewState(s *scenario.Scenario, vars map[string]any) *State {
	v := map[string]any{}
	for k, x := range vars {
		v[k] = x
	}
	return &State{Frames: []*Frame{{Vars: v, Cursors: []*Cursor{{Block: scenario.MainRef, Next: firstID(s.Steps)}}}}}
}

// Position は次に実行するステップの id。終わっていれば空。
func (st *State) Position() string {
	if len(st.Frames) == 0 {
		return ""
	}
	fr := st.Frames[len(st.Frames)-1]
	if len(fr.Cursors) == 0 {
		return ""
	}
	return fr.Cursors[len(fr.Cursors)-1].Next
}

// Rebase は止まった位置を、直したシナリオ next の同じ所に移す。移せなければエラーを返し、状態を変えない。
//
// ステップの列ごとに、直した列で最後に終えたステップのすぐ後から続ける(止まったステップが消えたり置き換わったりしていてもよい)。
// 列ごと消えた所は、終えたものとして抜ける。送信の途中で止まったステップは、同じ列に残っていればそのステップに置いたままにする
// (Run が送信済みとみなして先へ進む)。次のときは、二重に実行するか、実行するはずのステップを飛ばすので断る。
//   - 終えたステップがどれも残っていない(どこから続けるかわからない)。
//   - 送信の途中で止まったステップが、同じ列にない。
//   - 終えたステップ(送信の途中のものと、終えた分岐や繰り返しの中のものを含む)を、続きから実行するところ
//     (止まった回の続きの位置より後ろ、その入れ子、これから呼ぶ関数、止まった繰り返しの次の回)に移した。
//   - まだ実行していなかったステップを、続きから実行するところの外に移した。
//   - 止まった位置の関数や繰り返しが消えたか、止まった繰り返しの種類(for か while)が変わった。
//   - 止まった位置の列を、別の関数(か本体)へ移した。
func (st *State) Rebase(prev, next *scenario.Scenario) error {
	before, after := prev.Blocks(), next.Blocks()
	oldKind, newKind := map[string]scenario.StepKind{}, map[string]scenario.StepKind{}
	oldRef, newRef := map[string]string{}, map[string]string{} // ステップを含む列
	next.Walk(func(s *scenario.Step, b scenario.Block) {
		newKind[s.ID] = s.Kind()
		newRef[s.ID] = b.Ref()
	})
	pendingOp := ""
	prev.Walk(func(s *scenario.Step, b scenario.Block) {
		oldKind[s.ID] = s.Kind()
		oldRef[s.ID] = b.Ref()
		if s.ID == st.Pending {
			pendingOp = s.Op
		}
	})
	// 終えたステップ。終えたステップの中の列(終えた分岐や繰り返し)と、終えた呼び出しの関数のステップは、
	// 実行したかもしれないので終えたものとみなす。止まった位置のある列は、その位置までを終えたものとする。
	done, seen := map[string]bool{}, map[string]bool{}
	for _, fr := range st.Frames {
		for _, c := range fr.Cursors {
			seen[c.Block] = true
		}
	}
	var mark func(steps []*scenario.Step)
	enter := func(ref string, steps []*scenario.Step) {
		if !seen[ref] {
			seen[ref] = true
			mark(steps)
		}
	}
	mark = func(steps []*scenario.Step) {
		for _, s := range steps {
			done[s.ID] = true
			for _, b := range s.Blocks() {
				enter(b.Ref(), b.Steps)
			}
			if f := prev.Functions[s.Call]; f != nil {
				enter(scenario.FuncRef(s.Call), f.Steps)
			}
		}
	}
	for _, fr := range st.Frames {
		for _, c := range fr.Cursors {
			steps := before[c.Block].Steps
			mark(steps[:position(steps, c.Next)])
		}
	}
	if st.Pending != "" {
		done[st.Pending] = true
	}
	frames := make([]*Frame, len(st.Frames))
	for i, fr := range st.Frames {
		if fr.Func != "" && next.Functions[fr.Func] == nil {
			return fmt.Errorf("止まった位置の関数 %s が、直したシナリオにありません", fr.Func)
		}
		n := &Frame{Func: fr.Func, Vars: fr.Vars, As: fr.As}
		for _, c := range fr.Cursors {
			b, ok := after[c.Block]
			if !ok {
				break // 列ごと消えたので、終えたものとして抜ける
			}
			if root := rootOf(after, newRef, c.Block); root != frameRoot(fr) {
				return fmt.Errorf("止まった位置の列 %s が、直したシナリオでは別の関数(か本体)に移っています。止まった関数の中で直してください", c.Block)
			}
			nc := *c
			if c.Next == "" || c.Next != st.Pending {
				var err error
				if nc.Next, err = resumeAt(before[c.Block].Steps, b.Steps, c.Next); err != nil {
					return err
				}
			} else if indexOf(b.Steps, c.Next) < 0 {
				return fmt.Errorf("送信の途中で止まったステップ %s が、直したシナリオの同じ場所にありません。二重に送らないよう再開しません(送ったかを確かめ、id を変えずに直してください)", c.Next)
			}
			if c.Loop != nil && newKind[c.Loop.Step] != oldKind[c.Loop.Step] {
				// for と while では止まった位置の持ち方が違うので、種類を変えたら続けられない。
				return fmt.Errorf("止まった位置の繰り返し %s が、直したシナリオに同じ種類の繰り返し(for か while)としてありません", c.Loop.Step)
			}
			n.Cursors = append(n.Cursors, &nc)
		}
		frames[i] = n
	}
	// 続きから実行するところを、直す前と直したあとで比べる。見るのは移したステップだけ
	// (これから呼ぶのをやめた関数や、新しく足した呼び出しの中のステップは、移したのではない)。
	was, will := ahead(prev, st.Frames, st.Pending), ahead(next, frames, st.Pending)
	wasPassed, nowPassed := passed(prev, st.Frames, st.Pending), passed(next, frames, st.Pending)
	wasLater, willLater := later(prev, st.Frames), later(next, frames)
	for _, id := range slices.Sorted(maps.Keys(newRef)) {
		if newRef[id] == oldRef[id] && wasPassed[id] == nowPassed[id] {
			continue
		}
		switch {
		case done[id] && !was[id] && will[id]:
			return fmt.Errorf("直したシナリオでは、終えたステップ %s が続きから実行するところ(続きの位置より後ろ、これから呼ぶ関数など)にあるので、再開すると二重に実行します。ステップの順番を変えずに直してください", id)
		case done[id] && !wasLater[id] && willLater[id]:
			return fmt.Errorf("直したシナリオでは、終えたステップ %s が止まった繰り返しの中にあるので、再開すると次の回で二重に実行します。ステップの順番を変えずに直してください", id)
		case !done[id] && was[id] && !will[id]:
			return fmt.Errorf("直したシナリオでは、まだ実行していないステップ %s が続きの位置より前(か、もう実行しないところ)にあるので、再開すると飛ばします。ステップの順番を変えずに直してください", id)
		}
	}
	st.Frames = frames
	if st.Pending != "" && !st.Counted {
		// 直したシナリオでは送信の途中のステップが消えたり操作が変わったりするので、直す前の操作で数える。
		st.Uncounted = append(st.Uncounted, Uncounted{Step: st.Pending, Op: pendingOp})
		st.Counted = true
	}
	return nil
}

// frameRoot は、フレームのステップの列の根(本体か関数)。
func frameRoot(fr *Frame) string {
	if fr.Func == "" {
		return scenario.MainRef
	}
	return scenario.FuncRef(fr.Func)
}

// rootOf は、列 ref を入れ子にたどった根(本体か関数)。ref は ステップの id → それを含む列。
func rootOf(blocks map[string]scenario.Block, refOf map[string]string, ref string) string {
	for range len(blocks) + 1 {
		b, ok := blocks[ref]
		if !ok {
			return ""
		}
		if b.Name == "" {
			return b.Owner // 本体か関数そのもの
		}
		ref = refOf[b.Owner]
	}
	return ""
}

// passed は、frames の止まった列で、続きの位置より前にあるステップ。
func passed(sc *scenario.Scenario, frames []*Frame, pending string) map[string]bool {
	blocks := sc.Blocks()
	r := map[string]bool{}
	for _, fr := range frames {
		for _, c := range fr.Cursors {
			if b, ok := blocks[c.Block]; ok {
				for _, s := range b.Steps[:resumeIndex(b.Steps, c, pending)] {
					r[s.ID] = true
				}
			}
		}
	}
	return r
}

// resumeIndex は、列 steps で続きから実行する最初の位置。送信の途中のステップ pending は送ったものとして飛ばす。
func resumeIndex(steps []*scenario.Step, c *Cursor, pending string) int {
	at := position(steps, c.Next)
	if c.Next != "" && c.Next == pending {
		at++
	}
	return at
}

// ahead は、frames の位置から続けたときに、止まった回のうちに実行しうるステップ。続きの位置から後ろのステップと、
// その中の列、そこから呼ぶ関数。繰り返しの次の回は数えない(止まった回で飛ばしたり二重に実行したりしないかを見るため)。
// 送信の途中のステップ pending は送ったものとして除く。
func ahead(sc *scenario.Scenario, frames []*Frame, pending string) map[string]bool {
	blocks := sc.Blocks()
	r := reach{sc: sc, ids: map[string]bool{}, called: map[string]bool{}}
	for _, fr := range frames {
		for _, c := range fr.Cursors {
			if b, ok := blocks[c.Block]; ok {
				r.add(b.Steps[resumeIndex(b.Steps, c, pending):])
			}
		}
	}
	delete(r.ids, pending)
	return r.ids
}

// later は、frames の位置から続けたときに、止まった繰り返しの次の回で実行しうるステップ。
func later(sc *scenario.Scenario, frames []*Frame) map[string]bool {
	blocks := sc.Blocks()
	r := reach{sc: sc, ids: map[string]bool{}, called: map[string]bool{}}
	for _, fr := range frames {
		for _, c := range fr.Cursors {
			b, ok := blocks[c.Block]
			if ok && c.Loop != nil && (c.Loop.Items == nil || c.Loop.Pos+1 < len(c.Loop.Items)) {
				r.add(b.Steps)
			}
		}
	}
	return r.ids
}

// reach は、ステップの列から実行しうるステップ(中の列と、呼ぶ関数を含む)を集める。
type reach struct {
	sc     *scenario.Scenario
	ids    map[string]bool
	called map[string]bool
}

func (r reach) add(steps []*scenario.Step) {
	for _, s := range steps {
		r.ids[s.ID] = true
		for _, b := range s.Blocks() {
			r.add(b.Steps)
		}
		if f := r.sc.Functions[s.Call]; f != nil && !r.called[s.Call] {
			r.called[s.Call] = true
			r.add(f.Steps)
		}
	}
}

// position は、列 steps で id のステップの位置。id が空なら列の終わり。
func position(steps []*scenario.Step, id string) int {
	if id == "" {
		return len(steps)
	}
	return max(indexOf(steps, id), 0)
}

// resumeAt は、列 prev で next の前まで終えたとき、直した列 steps で次に実行するステップの id。
// 直した列で、終えたステップのうちいちばん後ろにあるもののすぐ後から続ける。
func resumeAt(prev, steps []*scenario.Step, next string) (string, error) {
	end := position(prev, next)
	last := -1
	for _, s := range prev[:end] {
		last = max(last, indexOf(steps, s.ID))
	}
	if last >= 0 {
		return firstID(steps[last+1:]), nil
	}
	if end > 0 {
		return "", errors.New("直したシナリオに、止まった位置の前で終えたステップがどれも残っていないので、どこから続けるかわかりません。終えたステップの id を変えずに直してください")
	}
	return firstID(steps), nil
}

func indexOf(steps []*scenario.Step, id string) int {
	return slices.IndexFunc(steps, func(s *scenario.Step) bool { return s.ID == id })
}

func firstID(steps []*scenario.Step) string {
	if len(steps) == 0 {
		return ""
	}
	return steps[0].ID
}

// Status は実行の結果の種類。
type Status string

const (
	Succeeded Status = "succeeded"
	Failed    Status = "failed"
	Waiting   Status = "waiting"
	Canceled  Status = "canceled"
)

// Outcome は Run の結果。
type Outcome struct {
	Status    Status
	Output    any
	Step      string // 失敗したステップの id
	Error     string
	WaitUntil time.Time
}

// Journal は実行の記録の書き込み先。
type Journal interface {
	// Save はステップを実行する前の状態を保存する。
	Save(st *State) error
	// Log はステップごとの記録を残す。
	Log(e Event) error
	// CountSince は、同じタスクでステップ step の操作を since 以降に実行した回数を返す。
	CountSince(step string, since time.Time) (int, error)
}

// Event はステップごとの記録。
type Event struct {
	Step    string    `json:"step,omitempty"`
	Kind    EventKind `json:"kind"`
	Message string    `json:"message"`
	Data    any       `json:"data,omitempty"`
}

// EventKind は記録の種類。
type EventKind = string

const (
	EventOp        EventKind = "op"        // 操作を実行した。送ってから失敗したときも残す(送信の上限はこれで数える)
	EventSent      EventKind = "sent"      // 外へ送った
	EventUncertain EventKind = "uncertain" // 送信の途中で止まったので、送信済みとみなした
	EventError     EventKind = "error"
	EventWait      EventKind = "wait"
	EventLog       EventKind = "log"
)

// Machine は 1 つの実行を進める。
type Machine struct {
	Scenario *scenario.Scenario
	Ops      Catalog
	State    *State
	Journal  Journal
	Env      *Env

	// parent は、このシナリオを LLM のツールとして実行しているステップの呼び出し。
	parent *Call
	// sentUnsaved は、送ったステップを終えたことを、まだ保存していないか。
	sentUnsaved bool

	index  map[string]loc
	blocks map[string]scenario.Block
	exprs  map[string]*scenario.Expr
	main   []string

	logMu  sync.Mutex
	logErr *StepError // 記録を残せなかった最初のエラー
}

type loc struct {
	block string
	idx   int
	step  *scenario.Step
}

// ErrWait は操作が実行を待たせるときに返す。
type ErrWait struct{ Until time.Time }

func (e *ErrWait) Error() string { return "待機: " + e.Until.Format(time.RFC3339) }

// StepError はステップで起きたエラー。
type StepError struct {
	Step string
	Err  error
}

func (e *StepError) Error() string { return fmt.Sprintf("ステップ %s: %v", e.Step, e.Err) }
func (e *StepError) Unwrap() error { return e.Err }

func (m *Machine) prepare() error {
	m.index = map[string]loc{}
	m.exprs = map[string]*scenario.Expr{}
	m.blocks = m.Scenario.Blocks()
	for ref, b := range m.blocks {
		for i, st := range b.Steps {
			m.index[st.ID] = loc{block: ref, idx: i, step: st}
		}
	}
	var extra []string
	if len(m.State.Frames) > 0 {
		for k := range m.State.Frames[0].Vars {
			extra = append(extra, k)
		}
	}
	m.main = scenario.MainScope(m.Scenario, extra)
	// 直したシナリオに切り替えたときに、止まった位置がそのまま使えるかを確かめる。
	for _, fr := range m.State.Frames {
		if fr.Func != "" {
			if _, ok := m.Scenario.Functions[fr.Func]; !ok {
				return fmt.Errorf("止まった位置の関数 %s がシナリオにありません", fr.Func)
			}
		}
		for _, c := range fr.Cursors {
			if c.Next != "" {
				l, ok := m.index[c.Next]
				if !ok || l.block != c.Block {
					if c.Next == m.State.Pending {
						return fmt.Errorf("送信の途中で止まったステップ %s が、シナリオの同じ場所にありません。二重に送らないよう再開しません(送ったかを確かめ、id を変えずに直してください)", c.Next)
					}
					return fmt.Errorf("止まった位置のステップ %s が、シナリオの同じ場所にありません", c.Next)
				}
			}
			if c.Loop != nil {
				if l, ok := m.index[c.Loop.Step]; !ok || (l.step.Kind() != scenario.KindFor && l.step.Kind() != scenario.KindWhile) {
					return fmt.Errorf("止まった位置の繰り返し %s がシナリオにありません", c.Loop.Step)
				}
			}
		}
	}
	return nil
}

func (m *Machine) scope(fr *Frame) []string {
	if fr.Func == "" {
		return m.main
	}
	return scenario.FuncScope(m.Scenario.Functions[fr.Func])
}

func (m *Machine) eval(ctx context.Context, fr *Frame, src string) (any, error) {
	key := fr.Func + "\x00" + src
	e, ok := m.exprs[key]
	if !ok {
		var err error
		e, err = scenario.CompileExpr(src, m.scope(fr))
		if err != nil {
			return nil, err
		}
		m.exprs[key] = e
	}
	return e.Eval(ctx, fr.Vars)
}

func truthy(v any) bool { return v != nil && v != false }

// Run は実行を進め、終わるか止まるまで戻らない。
func (m *Machine) Run(ctx context.Context) Outcome {
	if err := m.prepare(); err != nil {
		return Outcome{Status: Failed, Step: m.State.Position(), Error: err.Error()}
	}
	if p := m.State.Pending; p != "" && !m.State.Counted {
		// 送ったものとして、上限の回数に数える(直したシナリオなら、Rebase が直す前の操作で入れてある)。
		u := Uncounted{Step: p}
		if ix, ok := m.index[p]; ok {
			u.Op = ix.step.Op
		}
		m.State.Uncounted, m.State.Counted = append(m.State.Uncounted, u), true
	}
	if t := m.State.Sending; t != nil {
		// LLM のツールのシナリオの中で送っている途中だったステップも、送ったものとして数える。
		m.State.Uncounted, m.State.Sending = append(m.State.Uncounted, *t), nil
	}
	// 数えていないものは、先へ進めないとき(結果のない送信の途中など)も数える。
	// 1 つずつ残し、途中で失敗しても数えた分は数え直さない。
	for len(m.State.Uncounted) > 0 {
		u := m.State.Uncounted[0]
		if err := m.Journal.Log(Event{Step: u.Step, Kind: EventOp, Message: u.Op}); err != nil {
			return m.fail(u.Step, "実行の記録を保存できません: "+err.Error())
		}
		m.State.Uncounted = m.State.Uncounted[1:]
		if err := m.Journal.Save(m.State); err != nil {
			return m.fail(u.Step, "実行の状態を保存できません: "+err.Error())
		}
	}
	if p := m.State.Pending; p != "" {
		// 送ったあとで止まったか失敗したステップは、二重に送らないように送信済みとみなして先へ進む。
		// その結果は分からないので、結果を変数に入れるステップなら進まない(型のとおりの値を入れられないため)。
		fr := m.top()
		atPending := len(fr.Cursors) > 0 && fr.Cursors[len(fr.Cursors)-1].Next == p
		if atPending {
			if as := m.index[p].step.As; as != "" {
				return m.fail(p, fmt.Sprintf(
					"ステップ %s は送ったあとで止まったか失敗したため、結果 %s がありません。二重に送らないようやり直さず、結果がないまま先へも進みません。"+
						"送った先で結果を確かめ、シナリオを直してから再開してください(結果を使わないなら as を外します)", p, as))
			}
		}
		m.log(Event{Step: p, Kind: EventUncertain, Message: "送ったあとで止まったか失敗したため、二重に送らないよう、送信済みとみなして次のステップから続けます"})
		if err := m.takeLogErr(); err != nil {
			return Outcome{Status: Failed, Step: p, Error: err.Err.Error()}
		}
		m.State.Pending, m.State.Counted = "", false
		// 送信の途中のステップが列ごと消えていれば、終えたものとして抜けている(Rebase)。
		if atPending {
			fr.Cursors[len(fr.Cursors)-1].Next = m.nextID(m.index[p])
		}
		if err := m.Journal.Save(m.State); err != nil { // 越えたことを残す(次のステップの前に終わっても、再開で二度送らない)
			return m.fail(p, "実行の状態を保存できません: "+err.Error())
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			if serr := m.Journal.Save(m.State); serr != nil {
				return Outcome{Status: Failed, Step: m.State.Position(), Error: "中止しましたが、実行の状態を保存できません: " + serr.Error()}
			}
			return Outcome{Status: Canceled, Step: m.State.Position(), Error: "中止しました"}
		}
		done, out, err := m.step(ctx)
		var wait *ErrWait
		if err == nil || errors.As(err, &wait) {
			if lerr := m.takeLogErr(); lerr != nil {
				// 記録を残せなかったステップはもう終えているので、状態を残してから失敗にする(再開しても二重に送らない)。
				msg := lerr.Err.Error()
				if serr := m.Journal.Save(m.State); serr != nil {
					msg += "(実行の状態も保存できません: " + serr.Error() + ")"
				}
				return Outcome{Status: Failed, Step: lerr.Step, Error: msg}
			}
		}
		if err != nil {
			if wait != nil {
				if serr := m.Journal.Save(m.State); serr != nil {
					return Outcome{Status: Failed, Error: serr.Error()}
				}
				return Outcome{Status: Waiting, WaitUntil: wait.Until}
			}
			if ctx.Err() != nil {
				return Outcome{Status: Canceled, Step: m.State.Position(), Error: "中止しました"}
			}
			var se *StepError
			step := m.State.Position()
			if errors.As(err, &se) {
				step = se.Step
				err = se.Err
			}
			return m.fail(step, err.Error())
		}
		if done {
			if err := m.Journal.Save(m.State); err != nil {
				return Outcome{Status: Failed, Error: err.Error()}
			}
			return Outcome{Status: Succeeded, Output: out}
		}
	}
}

// fail はステップの失敗を記録して、失敗の結果を返す。
func (m *Machine) fail(step, msg string) Outcome {
	m.log(Event{Step: step, Kind: EventError, Message: msg})
	if lerr := m.takeLogErr(); lerr != nil {
		msg += "(" + lerr.Err.Error() + ")"
	}
	return Outcome{Status: Failed, Step: step, Error: msg}
}

func (m *Machine) top() *Frame { return m.State.Frames[len(m.State.Frames)-1] }

func (m *Machine) nextID(l loc) string {
	b := m.blockSteps(l.block)
	if l.idx+1 < len(b) {
		return b[l.idx+1].ID
	}
	return ""
}

func (m *Machine) blockSteps(ref string) []*scenario.Step {
	return m.blocks[ref].Steps
}

// log は記録を残す。残せなければ、実行をそのステップの失敗にする(Run が takeLogErr で見る)。
// 送ったものの記録が欠けたまま続けないため。LLM のツールとして実行しているシナリオなら、
// それを呼んだステップも失敗にする(ツールの失敗として LLM に返しただけでは、呼んだ側が続けてしまう)。
// 残せたかを返す。
func (m *Machine) log(e Event) bool {
	err := m.Journal.Log(e)
	if err == nil {
		return true
	}
	err = fmt.Errorf("実行の記録を保存できません: %w", err)
	step := e.Step
	for ; m != nil; m = m.caller() {
		m.logMu.Lock()
		if m.logErr == nil {
			m.logErr = &StepError{Step: step, Err: err}
		}
		m.logMu.Unlock()
		if m.parent != nil {
			step = m.parent.Step
		}
	}
	return false
}

// caller は、このシナリオを LLM のツールとして実行している Machine。
func (m *Machine) caller() *Machine {
	if m.parent == nil {
		return nil
	}
	return m.parent.machine
}

func (m *Machine) hasLogErr() bool {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	return m.logErr != nil
}

func (m *Machine) takeLogErr() *StepError {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	err := m.logErr
	m.logErr = nil
	return err
}

// step は 1 歩進める。シナリオが終われば done と出力を返す。
func (m *Machine) step(ctx context.Context) (bool, any, error) {
	fr := m.top()
	if len(fr.Cursors) == 0 {
		return m.finishFrame(ctx, nil, false)
	}
	cur := fr.Cursors[len(fr.Cursors)-1]
	if cur.Next == "" {
		return false, nil, m.endOfBlock(ctx, fr, cur)
	}
	l := m.index[cur.Next]
	s := l.step
	if err := m.Journal.Save(m.State); err != nil {
		return false, nil, err
	}
	wrap := func(err error) error {
		if err == nil {
			return nil
		}
		var wait *ErrWait
		if errors.As(err, &wait) {
			return err
		}
		return &StepError{Step: s.ID, Err: err}
	}
	next := m.nextID(l)
	switch s.Kind() {
	case scenario.KindSet:
		vals := map[string]any{}
		for k, src := range s.Set {
			v, err := m.eval(ctx, fr, src)
			if err != nil {
				return false, nil, wrap(err)
			}
			vals[k] = v
		}
		for k, v := range vals {
			fr.Vars[k] = v
		}
		cur.Next = next
	case scenario.KindIf:
		c, err := m.eval(ctx, fr, *s.If)
		if err != nil {
			return false, nil, wrap(err)
		}
		cur.Next = next
		body, name := s.Else, "else"
		if truthy(c) {
			body, name = s.Then, "then"
		}
		if len(body) > 0 {
			fr.Cursors = append(fr.Cursors, &Cursor{Block: s.ID + "/" + name, Next: body[0].ID})
		}
	case scenario.KindFor:
		v, err := m.eval(ctx, fr, s.In)
		if err != nil {
			return false, nil, wrap(err)
		}
		var items []any
		switch v := v.(type) {
		case nil:
		case []any:
			items = v
		default:
			return false, nil, wrap(fmt.Errorf("for の in が配列ではありません(%s)", scenario.TypeOf(v)))
		}
		cur.Next = next
		if len(items) > 0 && len(s.Do) > 0 {
			fr.Vars[s.For] = items[0]
			fr.Cursors = append(fr.Cursors, &Cursor{Block: s.ID + "/do", Next: s.Do[0].ID, Loop: &Loop{Step: s.ID, Items: items}})
		}
	case scenario.KindWhile:
		c, err := m.eval(ctx, fr, *s.While)
		if err != nil {
			return false, nil, wrap(err)
		}
		cur.Next = next
		if truthy(c) && len(s.Do) > 0 {
			fr.Cursors = append(fr.Cursors, &Cursor{Block: s.ID + "/do", Next: s.Do[0].ID, Loop: &Loop{Step: s.ID}})
		}
	case scenario.KindBreak:
		for len(fr.Cursors) > 0 {
			c := fr.Cursors[len(fr.Cursors)-1]
			fr.Cursors = fr.Cursors[:len(fr.Cursors)-1]
			if c.Loop != nil {
				break
			}
		}
	case scenario.KindCall:
		f := m.Scenario.Functions[s.Call]
		vars := map[string]any{}
		for _, p := range f.Params {
			vars[p] = nil
		}
		for k, src := range s.With {
			v, err := m.eval(ctx, fr, src)
			if err != nil {
				return false, nil, wrap(err)
			}
			vars[k] = v
		}
		cur.Next = next
		if len(m.State.Frames) >= maxCallDepth {
			return false, nil, wrap(fmt.Errorf("関数の呼び出しが %d 段を超えました", maxCallDepth))
		}
		m.State.Frames = append(m.State.Frames, &Frame{Func: s.Call, Vars: vars, As: s.As,
			Cursors: []*Cursor{{Block: scenario.FuncRef(s.Call), Next: firstID(f.Steps)}}})
	case scenario.KindReturn:
		v, err := m.eval(ctx, fr, *s.Return)
		if err != nil {
			return false, nil, wrap(err)
		}
		return m.finishFrame(ctx, v, true)
	case scenario.KindFail:
		v, err := m.eval(ctx, fr, *s.Fail)
		if err != nil {
			return false, nil, wrap(err)
		}
		msg, ok := v.(string)
		if !ok {
			b, _ := json.Marshal(v)
			msg = string(b)
		}
		return false, nil, wrap(errors.New(msg))
	case scenario.KindOp:
		v, err := m.op(ctx, fr, s)
		var wait *ErrWait
		if errors.As(err, &wait) {
			m.log(Event{Step: s.ID, Kind: EventWait, Message: "再開の予定: " + wait.Until.Format(time.RFC3339)})
			// 待ち終わったら次のステップから続ける。待つことを記録できなければ(Run が失敗にする)、
			// 再開したときに待ち直すよう、このステップに留まる。
			if !m.hasLogErr() {
				cur.Next = next
				m.State.Pending, m.State.Counted = "", false // 送ってから待つステップも、終えたので送信の途中ではない
			}
			return false, nil, err
		}
		if err != nil {
			return false, nil, wrap(err)
		}
		if s.As != "" {
			fr.Vars[s.As] = v
		}
		cur.Next = next
		if m.sentUnsaved {
			// 次のステップの前の保存を待たない(シナリオの終わりなら、output の失敗で保存せずに終わることがある)。
			m.sentUnsaved = false
			if err := m.Journal.Save(m.State); err != nil {
				return false, nil, wrap(fmt.Errorf("送ったことを保存できません: %w", err))
			}
		}
	}
	return false, nil, nil
}

const maxCallDepth = 200

// endOfBlock はステップの列の終わりに来たときの処理。繰り返しなら次の回へ進む(直したシナリオで繰り返しの中が
// 空になっていれば、始めるときと同じく繰り返さない)。
func (m *Machine) endOfBlock(ctx context.Context, fr *Frame, cur *Cursor) error {
	if lp := cur.Loop; lp != nil && len(m.index[lp.Step].step.Do) > 0 {
		s := m.index[lp.Step].step
		switch s.Kind() {
		case scenario.KindFor:
			lp.Pos++
			if lp.Pos < len(lp.Items) {
				fr.Vars[s.For] = lp.Items[lp.Pos]
				cur.Next = s.Do[0].ID
				return nil
			}
		case scenario.KindWhile:
			if err := m.Journal.Save(m.State); err != nil {
				return err
			}
			c, err := m.eval(ctx, fr, *s.While)
			if err != nil {
				return &StepError{Step: s.ID, Err: err}
			}
			if truthy(c) {
				cur.Next = s.Do[0].ID
				return nil
			}
		}
	}
	fr.Cursors = fr.Cursors[:len(fr.Cursors)-1]
	return nil
}

// finishFrame は関数かシナリオ本体を終える。
func (m *Machine) finishFrame(ctx context.Context, v any, returned bool) (bool, any, error) {
	fr := m.top()
	m.State.Frames = m.State.Frames[:len(m.State.Frames)-1]
	if len(m.State.Frames) == 0 {
		if !returned && m.Scenario.Output != "" {
			out, err := m.eval(ctx, fr, m.Scenario.Output)
			if err != nil {
				return false, nil, &StepError{Err: fmt.Errorf("output: %w", err)}
			}
			v = out
		}
		m.State.Frames = []*Frame{{Vars: fr.Vars}}
		return true, v, nil
	}
	if fr.As != "" {
		m.top().Vars[fr.As] = v
	}
	return false, nil, nil
}

func (m *Machine) op(ctx context.Context, fr *Frame, s *scenario.Step) (any, error) {
	op := m.Ops[s.Op]
	if op == nil {
		return nil, fmt.Errorf("操作 %s はありません", s.Op)
	}
	if l := s.Limit; l != nil {
		since := time.Now().Add(-time.Duration(scenario.LimitWindows[l.Per]) * time.Second)
		n, err := m.Journal.CountSince(s.ID, since)
		if err != nil {
			return nil, err
		}
		if n >= l.Max {
			return nil, fmt.Errorf("上限(%s あたり %d 回)に達したため実行しませんでした", scenario.LimitLabels[l.Per], l.Max)
		}
	}
	args := map[string]any{}
	for k, v := range s.Args {
		args[k] = v
	}
	for k, src := range s.With {
		v, err := m.eval(ctx, fr, src)
		if err != nil {
			return nil, err
		}
		args[k] = v
	}
	x := &Call{Env: m.Env, Step: s.ID, Scenario: m.Scenario, machine: m}
	if op.Sends {
		m.State.Pending = s.ID
		err := m.Journal.Save(m.State)
		// LLM のツールのシナリオなら、呼んだステップも送信の途中にする(このシナリオの状態は保存しないため)。
		if err == nil && m.parent != nil {
			err = m.parent.sending(&Uncounted{Step: m.parent.Step + ">" + s.ID, Op: s.Op})
		}
		if err != nil {
			m.State.Pending = ""
			return nil, fmt.Errorf("実行の状態を保存できないので、送りません: %w", err)
		}
	}
	v, err := op.Run(ctx, x, args)
	m.State.Pending = ""
	if op.Sends && m.parent != nil {
		// 送ったかは Sent が呼んだステップにも伝える。上限の回数に数えてから外す(先に外して落ちると数え損なう)。
		// 保存できなければ、呼んだステップが終わるときに保存し直す(成功したら次のステップの前に保存する。
		// Call.unsaved)ので、この操作の失敗にはしない。
		defer m.parent.sending(nil)
	}
	if err != nil {
		sent := x.sent.Load()
		if sent || x.wasShared() {
			// 送ってから(問い合わせで外へ渡してから)失敗したものも、上限の回数に数える。
			m.countOp(s.ID, s.Op, nil)
		}
		if m.parent == nil {
			// 送ったなら送信の途中のまま残し、再開で送信済みとみなす(もう数えたので、再開では数えない)。
			// 何も送らなかったなら、再開でこのステップをやり直す。
			wait := errors.As(err, new(*ErrWait))
			if sent { // 待つなら、次へ進めたときに外す(step)
				m.State.Pending, m.State.Counted = s.ID, true
			}
			if serr := m.Journal.Save(m.State); serr != nil {
				serr = fmt.Errorf("実行の状態を保存できません: %w", serr)
				if wait {
					return nil, serr // 待つことに紛れさせず、失敗にする
				}
				return nil, errors.Join(err, serr)
			}
		}
		return nil, err
	}
	m.countOp(s.ID, s.Op, summarize(v))
	if m.parent == nil && (op.Sends || x.sent.Load() || x.unsaved) {
		m.sentUnsaved = true // 送信の途中を外したことを、結果を変数に入れて次へ進めてから保存する(step)
	}
	return v, nil
}

// countOp は、上限の回数に数える記録を残す。残せなければ、再開で数えるよう、いちばん外のシナリオの実行の状態に
// 入れる(いちばん外のシナリオのステップなら、保存はそのステップを終えるときにする。記録を残せない実行は、
// そのあと失敗にする。Run)。
func (m *Machine) countOp(step, op string, data any) {
	if m.log(Event{Step: step, Kind: EventOp, Message: op, Data: data}) {
		return
	}
	root := m
	for root.parent != nil {
		step = root.parent.Step + ">" + step // subJournal と同じ id
		root = root.caller()
	}
	u := Uncounted{Step: step, Op: op}
	root.State.Uncounted = append(root.State.Uncounted, u)
	if root != m {
		if t := root.State.Sending; t != nil && *t == u {
			root.State.Sending = nil // 同じものを、送っている途中だったものとしても数えない
		}
		// 呼んだステップが終わるまで待たずに残す。保存できなくても、記録を残せないこの実行は失敗として知らせる。
		_ = root.Journal.Save(root.State)
	}
}

// summarize は記録に残す値を、大きすぎない形にする。
func summarize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	const max = 2000
	if len(b) <= max {
		return v
	}
	return text.Truncate(string(b), max)
}

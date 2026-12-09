package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/macrat/agentic-andy/internal/scenario"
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
		for j, c := range fr.Cursors {
			b, ok := after[c.Block]
			if !ok {
				// 列ごと消えたので、終えたものとして抜ける。送信の途中のステップをほかの所へ移したなら、
				// 送ったものとして飛ばせなくなる。
				if _, moved := newRef[st.Pending]; moved && slices.ContainsFunc(fr.Cursors[j:], func(c *Cursor) bool { return c.Next == st.Pending }) {
					return pendingMoved(st.Pending)
				}
				break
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
				return pendingMoved(c.Next)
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

func pendingMoved(id string) error {
	return fmt.Errorf("送信の途中で止まったステップ %s が、直したシナリオの同じ場所にありません。二重に送らないよう再開しません(送ったかを確かめ、id を変えずに直してください)", id)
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

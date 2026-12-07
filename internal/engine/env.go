package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/macrat/agentic-andy/internal/scenario"
)

// Op は操作。静的チェックでの振る舞い(OpSpec)と実行(Run)を 1 か所に書く。
type Op struct {
	*scenario.OpSpec
	// Sends は外へ送る操作か。送信の途中で止まったときは、再開しても二重に送らない。
	// 送る操作は、送ったかもしれない時点で Call.Sent を呼ぶ(呼ばずに終えたら、何も送っていない)。
	// この決まりで、操作を終えたときに送ったかが分かる。分からないのは、操作の途中でアプリが落ちたときだけ。
	// LLM のツールのシナリオを通してだけ送る操作(llm.chat)は false にする。そのシナリオで送り始めたときに、
	// 呼んだステップを送信の途中にする(問い合わせだけなら、止まっても再開でやり直せる)。
	Sends bool
	Run   func(ctx context.Context, c *Call, args map[string]any) (any, error)
}

// Catalog は名前で引ける操作の集まり。
type Catalog map[string]*Op

func (c Catalog) Op(name string) *scenario.OpSpec {
	if o, ok := c[name]; ok {
		return o.OpSpec
	}
	return nil
}

// Without は names の操作を除いた Catalog。
func (c Catalog) Without(names ...string) Catalog {
	n := maps.Clone(c)
	for _, name := range names {
		delete(n, name)
	}
	return n
}

// Add は操作を加える。
func (c Catalog) Add(ops ...*Op) Catalog {
	for _, o := range ops {
		c[o.Name] = o
	}
	return c
}

// Env は 1 つの実行の環境。操作はここから外の世界に触れる。
type Env struct {
	RunID          string
	TaskID         string
	WorkDir        string
	BrowserVisible bool
	Services       Services

	mu        sync.Mutex
	resources map[string]io.Closer
	order     []string
}

// Services は操作が使う、実行をまたいで続くもの。
type Services interface {
	// Secret は秘密情報の値。オリジンと名前で引く。
	Secret(origin, name string) (string, error)
	StoreGet(key string) (any, bool, error)
	StoreSet(key string, value any) error
	StoreDelete(key string) error
	StoreList(prefix string) ([]string, error)
	ArtifactSave(name string, data []byte) error
	ArtifactRead(name string) ([]byte, error)
	ArtifactList(prefix string) ([]ArtifactInfo, error)
	// Connection は設定にある接続先(LLM や Jev)。
	Connection(name string) (*Connection, error)
	// PostChat はアプリのチャット画面にメッセージを出す。taskID は送ったタスク(単発実行なら空)。
	PostChat(taskID, text string) error
}

type ArtifactInfo struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	SavedAt time.Time `json:"savedAt"`
}

// Connection は LLM や Jev の接続先。APIKey は OS のキーチェーンから読んだ値。
type Connection struct {
	Name     string `json:"name"`
	Provider string `json:"provider"` // openai, anthropic, google, openai-compatible, typesafe
	BaseURL  string `json:"baseUrl,omitempty"`
	APIKey   string `json:"-"`
}

// Resource は実行の間だけ使うもの(ブラウザ、MCP の接続など)を、key ごとに 1 つ開いて使い回す。
func (e *Env) Resource(key string, open func() (io.Closer, error)) (io.Closer, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if r, ok := e.resources[key]; ok {
		return r, nil
	}
	r, err := open()
	if err != nil {
		return nil, err
	}
	if e.resources == nil {
		e.resources = map[string]io.Closer{}
	}
	e.resources[key] = r
	e.order = append(e.order, key)
	return r, nil
}

// DropResource は壊れたものを閉じて、次に使うときに開き直させる。閉じるときのエラーを返す。
func (e *Env) DropResource(key string) error {
	e.mu.Lock()
	r, ok := e.resources[key]
	delete(e.resources, key)
	e.order = slices.DeleteFunc(e.order, func(k string) bool { return k == key }) // 開き直したら、開いた順の最後に入れ直す
	e.mu.Unlock()
	if !ok {
		return nil
	}
	return r.Close()
}

// Close は開いたものをすべて、開いた順と逆に閉じる。
func (e *Env) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var errs []error
	for i := len(e.order) - 1; i >= 0; i-- {
		if r, ok := e.resources[e.order[i]]; ok {
			errs = append(errs, r.Close())
		}
	}
	e.resources, e.order = nil, nil
	return errors.Join(errs...)
}

// Call は 1 回の操作の呼び出し。
type Call struct {
	Env      *Env
	Step     string
	Scenario *scenario.Scenario
	machine  *Machine
	sent     atomic.Bool // Sent はほかの goroutine から呼ばれてもよい
	unsaved  bool        // 送信の途中を外したことを保存できていない

	sharedMu sync.Mutex
	shared   map[string]bool
}

// Sent は外へ送ったものを記録する。実行の詳細と失敗カードの「すでに外へ送ったもの」になる。
// 送ったあとで失敗したステップは、再開しても二重に送らない。
func (c *Call) Sent(dest, what string) {
	// LLM のツールのシナリオで送ったものは、それを呼んだステップが送ったものでもある。
	c.markSent()
	c.machine.log(Event{Step: c.Step, Kind: EventSent, Message: what, Data: map[string]string{"dest": dest}})
}

// Shared は、問い合わせで外へデータを渡したことを、送り先ごとに一度だけ記録する。実行の詳細と失敗カードの
// 「すでに外へ送ったもの」になる。Sent と違い、渡したあとで失敗したステップも再開でやり直す
// (LLM や Jev への問い合わせのように、やり直しても外の世界を変えないもの)。
func (c *Call) Shared(dest, what string) {
	c.sharedMu.Lock()
	first := !c.shared[dest]
	if first {
		if c.shared == nil {
			c.shared = map[string]bool{}
		}
		c.shared[dest] = true
	}
	c.sharedMu.Unlock()
	if first {
		c.machine.log(Event{Step: c.Step, Kind: EventSent, Message: what, Data: map[string]string{"dest": dest}})
	}
}

// wasShared は、Shared で外へデータを渡したか。
func (c *Call) wasShared() bool {
	c.sharedMu.Lock()
	defer c.sharedMu.Unlock()
	return len(c.shared) > 0
}

// sending は、LLM のツールのシナリオで送る操作を始めるとき(そのステップ tool を渡す)と終えたとき(nil)に呼ぶ。
// 送っている途中か、送ったものがあれば、このステップを送信の途中として保存し、どちらでもなくなれば外す
// (再開でやり直せる)。送っている途中のツールのステップも保存し、落ちたら再開で上限の回数に数える。
// 始めるときに保存できなければ、何も変えずにエラーを返す(送らせない)。終えたときに保存できなければ、
// 状態は変えたうえでエラーを返し、このステップが失敗したら保存し直す(unsaved。成功したら、次のステップの前に保存する)。
// ツールの呼び出しは 1 つずつ進み、ツールのシナリオの中でさらにツールのシナリオは動かない(llm.chat を使えない)。
func (c *Call) sending(tool *Uncounted) error {
	m := c.machine
	want := ""
	if tool != nil || c.sent.Load() {
		want = c.Step
	}
	if m.State.Pending == want && m.State.Sending == nil && tool == nil {
		return nil
	}
	prev, prevTool := m.State.Pending, m.State.Sending
	m.State.Pending, m.State.Sending = want, tool
	if err := m.Journal.Save(m.State); err != nil {
		if tool != nil {
			m.State.Pending, m.State.Sending = prev, prevTool
		} else {
			c.unsaved = true
		}
		return err
	}
	c.unsaved = false
	return nil
}

// markSent は、このステップと、それを呼んだステップを送ったものとする。
func (c *Call) markSent() {
	for p := c; p != nil; p = p.machine.parent {
		p.sent.Store(true)
	}
}

// Log はステップの記録を残す。大きなデータは、ほかの記録と同じく縮めて残す。
func (c *Call) Log(msg string, data any) {
	c.machine.log(Event{Step: c.Step, Kind: EventLog, Message: msg, Data: summarize(data)})
}

// Ops は実行中の操作の一覧(LLM のツールで、操作を調べるときに使う)。
func (c *Call) Ops() Catalog { return c.machine.Ops }

// RunScenario は、この実行の環境で別のシナリオを最後まで実行する(LLM のツールで使う)。
// 記録はこのステップの記録として残す。状態は保存しないので、待つステップはこの呼び出しの中で待ってから続ける。
func (c *Call) RunScenario(ctx context.Context, s *scenario.Scenario, ops Catalog) Outcome {
	if err := c.Unrecorded(); err != nil {
		return Outcome{Status: Failed, Error: err.Error()}
	}
	sub := &Machine{Scenario: s, Ops: ops, State: NewState(s, nil), Env: c.Env, parent: c,
		Journal: &subJournal{call: c, prefix: c.Step + ">"}}
	for {
		out := sub.Run(ctx)
		if out.Status != Waiting {
			return out
		}
		t := time.NewTimer(time.Until(out.WaitUntil))
		select {
		case <-ctx.Done():
			t.Stop()
			return Outcome{Status: Canceled, Step: out.Step, Error: ctx.Err().Error()}
		case <-t.C:
		}
	}
}

// Unrecorded は、このステップの記録を残せなくなっていればエラーを返す。LLM のツールが外へ送る前に確かめ、
// 記録の欠けたまま送らない(前のツールの記録を残せなくても、LLM は次のツールを呼ぶことがある)。
func (c *Call) Unrecorded() error {
	if c.machine.hasLogErr() {
		return errors.New("実行の記録を保存できないため、実行しません")
	}
	return nil
}

// subJournal は、LLM のツールのシナリオの記録を、呼んだステップの記録として残す。状態は保存しない
// (送信の途中は、呼んだステップの状態として保存する。Call.sending)。
type subJournal struct {
	call   *Call
	prefix string
}

func (j *subJournal) Save(*State) error { return nil }

func (j *subJournal) Log(e Event) error {
	e.Step = j.prefix + e.Step
	return j.call.machine.Journal.Log(e)
}

func (j *subJournal) CountSince(step string, since time.Time) (int, error) {
	return j.call.machine.Journal.CountSince(j.prefix+step, since)
}

// ArgString は引数を文字列として読む。
func ArgString(args map[string]any, name string) (string, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("引数 %s は文字列でなければなりません(%s)", name, scenario.TypeOf(v))
	}
	return s, nil
}

// ArgNumber は引数を数として読む。なければ def。
func ArgNumber(args map[string]any, name string, def float64) (float64, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return def, nil
	}
	f, ok := v.(float64)
	if !ok {
		return 0, fmt.Errorf("引数 %s は数でなければなりません(%s)", name, scenario.TypeOf(v))
	}
	return f, nil
}

// StringList は文字列の配列を読む。nil なら空で ok。
func StringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, v == nil
	}
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

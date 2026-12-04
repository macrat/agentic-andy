// Package op は、シナリオの op ステップが呼ぶ操作の定義と、操作が 1 回の実行の中で使うものを表す。
//
// 操作の実装は ops の下に、ファイル・PDF・ブラウザ・LLM・MCP などの種類ごとに置く。
package op

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// ArgKind は引数の書き方。
type ArgKind int

const (
	// Expr は式。評価した値が Schema に合うかは実行時に確かめる。
	Expr ArgKind = iota
	// Literal は書いたままの JSON。式は使えず、読み込むときに Schema で確かめる。
	// 承認画面に出す送り先のように、実行せずに決まる必要があるものに使う。
	Literal
	// Fill は、値が式か `{"$secret": 名前}` のオブジェクト。秘密情報を渡せるのはここだけ。
	Fill
)

// Arg は操作の引数。
type Arg struct {
	Name        string
	Kind        ArgKind
	Optional    bool
	Description string
	// Schema は値の JSON Schema。Fill では各値(秘密情報を除く)の JSON Schema。
	Schema map[string]any

	compiled *schema.Schema
}

// Spec は操作の定義。
type Spec struct {
	Name string
	// Output は出力の説明。
	Output string
	Args   []*Arg
	// Effect なら、2 回動かすと外に影響が残りうる。
	Effect bool
	// Browser なら、ブラウザを使う。シナリオの origins が要り、同時に動く回の中では使えない。
	Browser bool
	// Destination は承認画面に出す送り先のうち、書いた引数から静的に決まるもの。nil や空なら操作名。
	Destination func(written map[string]any) string
	Run         func(ctx context.Context, call *Call) (any, error)
}

// Arg は名前の引数の定義を返す。
func (s *Spec) Arg(name string) *Arg {
	for _, a := range s.Args {
		if a.Name == name {
			return a
		}
	}
	return nil
}

// Schema は引数の JSON Schema をコンパイルして返す。Schema がなければ nil。
func (a *Arg) CompiledSchema() *schema.Schema {
	if a.Schema != nil && a.compiled == nil {
		a.compiled = schema.MustCompile(a.Schema)
	}
	return a.compiled
}

// Catalog は名前から操作を引く表。
type Catalog map[string]*Spec

// NewCatalog は操作の種類を表にする。名前が重なれば panic する。
func NewCatalog(families ...Family) Catalog {
	c := Catalog{}
	for _, f := range families {
		for _, s := range f.Specs {
			if _, dup := c[s.Name]; dup {
				panic("操作の名前が重なっています: " + s.Name)
			}
			for _, a := range s.Args {
				a.CompiledSchema()
			}
			c[s.Name] = s
		}
	}
	return c
}

// Names は操作の名前を順に並べて返す。
func (c Catalog) Names() []string {
	names := make([]string, 0, len(c))
	for n := range c {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// CheckArgs は評価済みの引数が各引数の Schema に合うかを確かめる。
func (s *Spec) CheckArgs(args map[string]any) error {
	var errs diag.List
	for _, a := range s.Args {
		v, ok := args[a.Name]
		sch := a.CompiledSchema()
		if !ok || sch == nil {
			continue
		}
		if a.Kind == Fill {
			fields, _ := v.(map[string]any)
			for k, f := range fields {
				if _, secret := f.(expr.Secret); !secret {
					errs = append(errs, sch.Validate(f, diag.Pointer("", a.Name, k))...)
				}
			}
			continue
		}
		errs = append(errs, sch.Validate(v, diag.Pointer("", a.Name))...)
	}
	if len(errs) > 0 {
		return fmt.Errorf("引数が合いません: %w", errs)
	}
	return nil
}

// Call は 1 回の操作の呼び出し。
type Call struct {
	// Args は評価済みの引数。Fill の秘密情報は expr.Secret のまま届く。
	Args map[string]any
	Env  *Env

	mu       sync.Mutex
	revealed []string
}

// String は引数を文字列として返す。なければ空。
func (c *Call) String(name string) string {
	return expr.Text(c.Args[name])
}

// Has は引数が書かれているか。
func (c *Call) Has(name string) bool {
	_, ok := c.Args[name]
	return ok
}

// Reveal は Fill の値を文字列にする。秘密情報なら、入力先のオリジンで保管庫から引く。
// 引いた値は、操作のエラーメッセージから伏せる。
func (c *Call) Reveal(ctx context.Context, value any, origin string) (string, error) {
	s, ok := value.(expr.Secret)
	if !ok {
		return expr.Text(value), nil
	}
	v, err := c.Env.Secrets.Get(ctx, origin, s.Name)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.revealed = append(c.revealed, v)
	c.mu.Unlock()
	return v, nil
}

// Redact は err のメッセージから、この呼び出しで引いた秘密情報を伏せる。
func (c *Call) Redact(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.revealed) == 0 {
		return err
	}
	msg := err.Error()
	for _, v := range c.revealed {
		msg = strings.ReplaceAll(msg, v, "***")
	}
	return errors.New(msg)
}

// Env は 1 回の実行の中で操作が共有するもの。
type Env struct {
	RunID string
	// Workdir はシナリオの作業フォルダ。ファイル操作はこの中に限る。
	Workdir *os.Root
	// Origins はブラウザで開けるオリジン。
	Origins []string
	Secrets secrets.Store
	// Settings は実行を始めたときの設定。種類ごとの節の JSON。
	Settings map[string]json.RawMessage
	// StateDir は、この実行が再開のために状態(ブラウザの Cookie など)を置くフォルダ。
	StateDir string

	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	mu    sync.Mutex
	value io.Closer
}

// Session は、key のものを実行の中で open で作り、使い回す。作れなかったときは次に呼ばれたときに作り直す。
// 実行の終わりに Close する。
func Session[T io.Closer](ctx context.Context, env *Env, key string, open func(context.Context) (T, error)) (T, error) {
	env.mu.Lock()
	if env.sessions == nil {
		env.sessions = map[string]*session{}
	}
	s, ok := env.sessions[key]
	if !ok {
		s = &session{}
		env.sessions[key] = s
	}
	env.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.value == nil {
		v, err := open(ctx)
		if err != nil {
			var zero T
			return zero, err
		}
		s.value = v
	}
	return s.value.(T), nil
}

// Close は実行の中で作ったものをすべて閉じる。
func (env *Env) Close() error {
	env.mu.Lock()
	defer env.mu.Unlock()
	var errs []error
	for _, s := range env.sessions {
		if s.value != nil {
			errs = append(errs, s.value.Close())
		}
	}
	env.sessions = nil
	return errors.Join(errs...)
}

// Family は操作の種類。設定の節を持つなら Section にその名前と JSON Schema を書く。
type Family struct {
	Specs []*Spec
	// Section は設定の節の名前。空なら設定を持たない。
	Section string
	// SettingsSchema は設定の節の JSON Schema。
	SettingsSchema map[string]any
}

// Settings は設定の節を読む。節がなければ T のゼロ値を返す。
func Settings[T any](env *Env, section string) (T, error) {
	var v T
	raw, ok := env.Settings[section]
	if !ok || len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("設定 %s が読めません: %w", section, err)
	}
	return v, nil
}

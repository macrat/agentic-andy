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
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/schema"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// NonEmptyString は空でない文字列の JSON Schema。
var NonEmptyString = map[string]any{"type": "string", "minLength": 1}

// SecretSchema は、保管庫の秘密情報の名前を書いた `{"$secret": 名前}` の JSON Schema。
var SecretSchema = map[string]any{
	"type": "object", "additionalProperties": false, "required": []any{"$secret"},
	"properties":  map[string]any{"$secret": NonEmptyString},
	"description": "保管庫の秘密情報の名前。値は入力先のオリジンで引く",
}

// ValueSchema は設定の値(Value)の JSON Schema。
var ValueSchema = map[string]any{"anyOf": []any{map[string]any{"type": "string"}, SecretSchema}}

// Value は設定に書く値。文字列か、`{"$secret": 名前}` を読んだ expr.Secret。Env.Reveal で文字列にする。
type Value struct{ V any }

func (v Value) MarshalJSON() ([]byte, error) { return json.Marshal(v.V) }

func (v *Value) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		v.V = text
		return nil
	}
	var ref struct {
		Name string `json:"$secret"`
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		return err
	}
	v.V = expr.Secret{Name: ref.Name}
	return nil
}

// Reveal は値を文字列にする。秘密情報なら origin で保管庫から引く(Env.Reveal)。書いていなければ空。
func (v Value) Reveal(ctx context.Context, env *Env, origin string) (string, error) {
	if v.V == nil {
		return "", nil
	}
	return env.Reveal(ctx, v.V, origin)
}

// ArgKind は引数の書き方。
type ArgKind int

const (
	// Expr は式。評価した値が Schema に合うかは実行時に確かめる。
	Expr ArgKind = iota
	// Literal は書いたままの JSON。式は使えず、読み込むときに Schema で確かめる。
	// 承認画面に出す送り先のように、実行せずに決まる必要があるものに使う。
	Literal
	// Fill は、`{"selector": 入力先, "value": 式か {"$secret": 名前}}` を入力する順に並べた配列。秘密情報を渡せるのはここだけ。
	// 評価した値は FillFields で読む。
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
	// Check は Literal の値を、Schema では書けない決まりで読み込むときに確かめる。
	Check func(v any) error
	// Reads なら、値は作業フォルダのファイルのパス(かその配列)で、操作はその中身を送り先に渡す。承認画面に出どころとして出す。
	Reads bool

	once     sync.Once
	compiled *schema.Schema
}

// Compiled は Schema をコンパイルしたもの。Schema がなければ nil。
func (a *Arg) Compiled() *schema.Schema {
	a.once.Do(func() {
		if a.Schema != nil {
			a.compiled = schema.MustCompile(a.Schema)
		}
	})
	return a.compiled
}

// Spec は操作の定義。
type Spec struct {
	Name string
	// Output は出力の説明。
	Output string
	Args   []*Arg
	// Effect なら、2 回動かすと外に影響が残りうる。
	Effect bool
	// Traceless なら、実行の作業フォルダの外に何も残さない(読むだけか、作業フォルダの中だけを変える)。
	// 試しに動かすときは、Traceless の操作と、次の Navigate の印を付けた呼び出しだけを動かす。
	Traceless bool
	// Navigate は、書いたままの値が true なら、読むための呼び出し(ログイン・検索・ページ移動)だという印の引数の名前。
	// 印を付けた呼び出しは、書いたままの値・引数・秘密情報・ブラウザで読んだものだけを渡すなら、試しに動かすときも動かす。
	Navigate string
	// Browser なら、ブラウザを使う。シナリオの origins が要り、同時に動く回の中では使えない。
	Browser bool
	// URL は開くページの URL の引数の名前。書いたままの URL は origins の中にあるかを読み込むときに確かめ、
	// 承認画面の送り先にも出す。
	URL string
	// Destination は承認画面に出す送り先のうち、書いた引数から静的に決まるもの。nil や空なら URL か操作名。
	Destination func(written map[string]any) string
	Run         func(ctx context.Context, call *Call) (any, error)
}

// To は承認画面に出す送り先を返す。
func (s *Spec) To(written map[string]any) string {
	if s.Destination != nil {
		if d := s.Destination(written); d != "" {
			return d
		}
	}
	if u, ok := written[s.URL].(string); ok && s.URL != "" {
		return s.Name + ":" + u
	}
	return s.Name
}

// CheckArgs は評価済みの引数が各引数の Schema に合うかを確かめる。Literal は読み込むときに確かめてある。
func (s *Spec) CheckArgs(args map[string]any) error {
	var errs diag.List
	for _, a := range s.Args {
		v, ok := args[a.Name]
		sch := a.Compiled()
		if !ok || sch == nil || a.Kind == Literal {
			continue
		}
		if a.Kind == Fill {
			for i, f := range FillFields(v) {
				if _, secret := f.Value.(expr.Secret); !secret {
					errs = append(errs, sch.Validate(f.Value, diag.Pointer("", a.Name, i, "value"))...)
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

// Family は操作の種類。設定の節を持つなら Section にその名前と JSON Schema を書く。
type Family struct {
	Specs []*Spec
	// Section は設定の節の名前。空なら設定を持たない。
	Section string
	// SettingsSchema は設定の節の JSON Schema。
	SettingsSchema map[string]any
}

// Catalog はシナリオで使える操作と、その設定の節。
type Catalog struct {
	specs    map[string]*Spec
	sections map[string]map[string]any
	compiled map[string]*schema.Schema
}

// NewCatalog は操作の種類をまとめる。名前が重なれば panic する。
func NewCatalog(families ...Family) *Catalog {
	c := &Catalog{specs: map[string]*Spec{}, sections: map[string]map[string]any{}, compiled: map[string]*schema.Schema{}}
	for _, f := range families {
		for _, s := range f.Specs {
			if _, dup := c.specs[s.Name]; dup {
				panic("操作の名前が重なっています: " + s.Name)
			}
			for _, a := range s.Args {
				a.Compiled()
			}
			c.specs[s.Name] = s
		}
		if f.Section != "" {
			c.sections[f.Section] = f.SettingsSchema
			c.compiled[f.Section] = schema.MustCompile(f.SettingsSchema)
		}
	}
	return c
}

// Spec は名前の操作を返す。
func (c *Catalog) Spec(name string) (*Spec, bool) {
	s, ok := c.specs[name]
	return s, ok
}

// Names は操作の名前を順に並べて返す。
func (c *Catalog) Names() []string { return slices.Sorted(maps.Keys(c.specs)) }

// SettingsSchema は設定全体の JSON Schema。
func (c *Catalog) SettingsSchema() map[string]any {
	return map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"properties":           c.sections,
		"additionalProperties": false,
	}
}

// CheckSettings は設定を節ごとの JSON Schema で確かめる。
func (c *Catalog) CheckSettings(settings map[string]json.RawMessage) diag.List {
	var errs diag.List
	for _, name := range slices.Sorted(maps.Keys(settings)) {
		path := diag.Pointer("", name)
		sch, ok := c.compiled[name]
		if !ok {
			errs.Add(path, "知らない設定です")
			continue
		}
		var v any
		if err := json.Unmarshal(settings[name], &v); err != nil {
			errs.Add(path, "JSON として読めません: %v", err)
			continue
		}
		errs = append(errs, sch.Validate(v, path)...)
	}
	return errs
}

// FillField は Fill の 1 つの組。
type FillField struct {
	Selector string
	// Value は評価した値。秘密情報は expr.Secret のまま。
	Value any
}

// FillFields は評価した Fill の引数を、書いた順に読む。
func FillFields(v any) []FillField {
	items, _ := v.([]any)
	fields := make([]FillField, 0, len(items))
	for _, item := range items {
		m, _ := item.(map[string]any)
		sel, _ := m["selector"].(string)
		fields = append(fields, FillField{Selector: sel, Value: m["value"]})
	}
	return fields
}

// Call は 1 回の操作の呼び出し。
type Call struct {
	// Args は評価済みの引数。Fill の秘密情報は expr.Secret のまま届く。
	Args map[string]any
	Env  *Env
}

// String は引数を文字列として返す。なければ空。
func (c *Call) String(name string) string {
	return expr.Text(c.Args[name])
}

// Artifacts は実行のアーティファクトの保存先と、同じタスクのアーティファクトの読み出し元。
type Artifacts interface {
	// Save は content を name のアーティファクトとして置く。同じ実行の同じ名前は置き換える。
	Save(ctx context.Context, name string, content io.Reader) error
	// Find は、同じタスクのアーティファクトのうち、名前が pattern(path.Match)に合うものの名前を返す。
	Find(ctx context.Context, pattern string) ([]string, error)
	// Open は、同じタスクの name のアーティファクトのうち、いちばん新しいものを開く。
	Open(ctx context.Context, name string) (io.ReadCloser, error)
}

// Values は、タスクや実行をまたいで共有する値の置き場。store は置き場の名前。
type Values interface {
	// Get は値を返す。なければ ok が false。
	Get(ctx context.Context, store, key string) (value any, ok bool, err error)
	Set(ctx context.Context, store, key string, value any) error
	// Delete は値を消す。なくてもよい。
	Delete(ctx context.Context, store, key string) error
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
	// Artifacts は、この実行のアーティファクトの保存先。作業フォルダは実行が終わると消えるので、残すものはここに置く。
	Artifacts Artifacts
	// Values は、タスクや実行をまたいで共有する値の置き場。
	Values Values

	mu       sync.Mutex
	sessions map[string]*session
	// revealed は、この実行で保管庫から引いた秘密情報。
	revealed []string
}

// Reveal は、Fill や設定の値を文字列にする。秘密情報(expr.Secret)なら、入力先のオリジンで保管庫から引く。
// 引いた値は、この実行のあいだ、操作のエラーメッセージから伏せる。
func (env *Env) Reveal(ctx context.Context, value any, origin string) (string, error) {
	s, ok := value.(expr.Secret)
	if !ok {
		return expr.Text(value), nil
	}
	if origin == "" {
		return "", fmt.Errorf("秘密情報 %s を引くオリジンがありません", s.Name)
	}
	v, err := env.Secrets.Get(ctx, origin, s.Name)
	if err != nil {
		return "", err
	}
	if v != "" {
		env.mu.Lock()
		env.revealed = append(env.revealed, v)
		env.mu.Unlock()
	}
	return v, nil
}

// Redact は err のメッセージから、この実行で引いた秘密情報を伏せる。
func (env *Env) Redact(err error) error {
	env.mu.Lock()
	defer env.mu.Unlock()
	if len(env.revealed) == 0 {
		return err
	}
	return errors.New(env.redact(err.Error()))
}

func (env *Env) redact(text string) string {
	for _, v := range env.revealed {
		text = strings.ReplaceAll(text, v, "***")
	}
	return text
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

// ErrLoginRequired は、ブラウザのセッションが切れてログインのページが出ていること。
// 実行器はシナリオの login の関数でログインし直し、操作をやり直す。
var ErrLoginRequired = errors.New("ログインのページが出ています。セッションが切れたようです")

// Login は、操作に伝える、ログインのページの見分け方。
type Login struct {
	// When はログインのページにだけある要素の CSS セレクタ。
	When string
	// Active なら、ログインし直している最中。ログインのページが出ていても ErrLoginRequired にしない。
	Active bool
}

type loginKey struct{}

// WithLogin は、ログインのページの見分け方を操作に伝える。
func WithLogin(ctx context.Context, l Login) context.Context {
	return context.WithValue(ctx, loginKey{}, l)
}

// LoginOf は WithLogin で伝えた見分け方を返す。伝えていなければ ok が false。
func LoginOf(ctx context.Context) (l Login, ok bool) {
	l, ok = ctx.Value(loginKey{}).(Login)
	return l, ok
}

// Inspector は、実行が失敗したときに、調べる材料として今の状態を文章で書き出せるもの。Session で作るものが持つ。
type Inspector interface {
	Inspect(ctx context.Context) (string, error)
}

// Inspect は、実行の中で作ったもののうち Inspector を持つものの今の状態を、Session のキーごとに返す。
// この実行で引いた秘密情報は伏せる。書き出せなかったものは、その理由を書く。
func (env *Env) Inspect(ctx context.Context) map[string]string {
	env.mu.Lock()
	inspectors := map[string]*session{}
	for key, s := range env.sessions {
		if _, ok := s.value.(Inspector); ok {
			inspectors[key] = s
		}
	}
	env.mu.Unlock()
	out := map[string]string{}
	for key, s := range inspectors {
		s.mu.Lock()
		text, err := s.value.(Inspector).Inspect(ctx)
		s.mu.Unlock()
		if err != nil {
			text = "書き出せませんでした: " + err.Error()
		}
		out[key] = text
	}
	env.mu.Lock()
	defer env.mu.Unlock()
	for key, text := range out {
		out[key] = env.redact(text)
	}
	return out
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

// MkdirParent は、作業フォルダの中のパス p を置くフォルダがなければ作る。
func MkdirParent(root *os.Root, p string) error {
	if dir := path.Dir(filepath.ToSlash(p)); dir != "." {
		return root.MkdirAll(dir, 0o755)
	}
	return nil
}

// CopyIn は r の中身を作業フォルダ root の p に書く。フォルダがなければ作る。
func CopyIn(root *os.Root, p string, r io.Reader) error {
	if err := MkdirParent(root, p); err != nil {
		return err
	}
	out, err := root.Create(p)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, r)
	return errors.Join(err, out.Close())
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

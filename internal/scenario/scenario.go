// Package scenario はシナリオの書式・型・静的チェックを扱う。
//
// シナリオは JSON で書く。式は jq で書き、変数は $名前 で参照する。
// ステップ(step)は次のどれか 1 つの形をとり、すべてのステップに一意な id を付ける。
//
//	{"id": "a", "set": {"count": "$count + 1"}}
//	{"id": "b", "if": "$count > 3", "then": [...], "else": [...]}
//	{"id": "c", "for": "item", "in": "$items", "do": [...]}
//	{"id": "d", "while": "$count < 10", "do": [...]}
//	{"id": "e", "break": true}
//	{"id": "f", "call": "関数名", "with": {"引数": "式"}, "as": "変数"}
//	{"id": "g", "op": "操作名", "args": {"固定の引数": 値}, "with": {"式で渡す引数": "式"}, "as": "変数", "limit": {"max": 10, "per": "day"}}
//	{"id": "h", "return": "式"}
//	{"id": "i", "fail": "式"}
package scenario

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
)

type Scenario struct {
	// MCP はシナリオから呼ぶ MCP サーバー。キーは op の args.server で指す名前。
	MCP       map[string]*MCPServer `json:"mcp,omitempty"`
	Functions map[string]*Function  `json:"functions,omitempty"`
	Steps     []*Step               `json:"steps"`
	// Output はシナリオの出力を作る式。省略すると null。
	Output string `json:"output,omitempty"`
}

type Function struct {
	Params []string `json:"params,omitempty"`
	Steps  []*Step  `json:"steps"`
}

// MCPServer は Command(標準入出力で話すローカルのプログラム)か URL(Streamable HTTP)のどちらか。
type MCPServer struct {
	Command []string `json:"command,omitempty"`
	URL     string   `json:"url,omitempty"`
	// Secret は URL のオリジンに結び付いた秘密情報の名前。Authorization: Bearer で送る。
	Secret string `json:"secret,omitempty"`
}

type Step struct {
	ID   string `json:"id"`
	Note string `json:"note,omitempty"`

	Set map[string]string `json:"set,omitempty"`

	If   *string `json:"if,omitempty"`
	Then []*Step `json:"then,omitempty"`
	Else []*Step `json:"else,omitempty"`

	For   string  `json:"for,omitempty"`
	In    string  `json:"in,omitempty"`
	While *string `json:"while,omitempty"`
	Do    []*Step `json:"do,omitempty"`

	Break bool `json:"break,omitempty"`

	Call string `json:"call,omitempty"`

	Op    string            `json:"op,omitempty"`
	Args  map[string]any    `json:"args,omitempty"`
	With  map[string]string `json:"with,omitempty"`
	As    string            `json:"as,omitempty"`
	Limit *Limit            `json:"limit,omitempty"`

	Return *string `json:"return,omitempty"`
	Fail   *string `json:"fail,omitempty"`
}

// Limit は op のステップを実行できる回数の上限。同じタスクのすべての実行で数える。
type Limit struct {
	Max int    `json:"max"`
	Per string `json:"per"` // hour, day, week
}

// StepKind はステップの形。
type StepKind string

const (
	KindSet    StepKind = "set"
	KindIf     StepKind = "if"
	KindFor    StepKind = "for"
	KindWhile  StepKind = "while"
	KindBreak  StepKind = "break"
	KindCall   StepKind = "call"
	KindOp     StepKind = "op"
	KindReturn StepKind = "return"
	KindFail   StepKind = "fail"
)

// Kind はステップの形を返す。形が 1 つに決まらなければ空文字列。
func (s *Step) Kind() StepKind {
	var kinds []StepKind
	if s.Set != nil {
		kinds = append(kinds, KindSet)
	}
	if s.If != nil {
		kinds = append(kinds, KindIf)
	}
	if s.For != "" {
		kinds = append(kinds, KindFor)
	}
	if s.While != nil {
		kinds = append(kinds, KindWhile)
	}
	if s.Break {
		kinds = append(kinds, KindBreak)
	}
	if s.Call != "" {
		kinds = append(kinds, KindCall)
	}
	if s.Op != "" {
		kinds = append(kinds, KindOp)
	}
	if s.Return != nil {
		kinds = append(kinds, KindReturn)
	}
	if s.Fail != nil {
		kinds = append(kinds, KindFail)
	}
	if len(kinds) != 1 {
		return ""
	}
	return kinds[0]
}

// Blocks はステップが持つ入れ子のステップの列を、名前つきで返す。
func (s *Step) Blocks() []Block {
	switch s.Kind() {
	case KindIf:
		return []Block{{Owner: s.ID, Name: "then", Steps: s.Then}, {Owner: s.ID, Name: "else", Steps: s.Else}}
	case KindFor, KindWhile:
		return []Block{{Owner: s.ID, Name: "do", Steps: s.Do}}
	}
	return nil
}

// Block はステップの列。Ref で一意に指せる。
type Block struct {
	Owner string // 持ち主のステップの id。本体なら MainRef、関数なら FuncRef(名前)
	Name  string
	Steps []*Step
}

func (b Block) Ref() string {
	if b.Name == "" {
		return b.Owner
	}
	return b.Owner + "/" + b.Name
}

// MainRef は本体のステップの列を指す。
const MainRef = "main"

// FuncRef は関数のステップの列を指す。
func FuncRef(name string) string { return "fn:" + name }

// Parse は JSON をシナリオとして読む。知らないキーはエラーにする。
func Parse(data []byte) (*Scenario, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var s Scenario
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("シナリオの JSON を読めません: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("シナリオの JSON の後ろに余計なものがあります")
	}
	if err := s.noNulls(); err != nil {
		return nil, err
	}
	return &s, nil
}

// noNulls は、null のステップと関数がないかを確かめる(ほかの処理はどれも、ステップと関数があるものとして読む)。
func (s *Scenario) noNulls() error {
	var walk func(Block) error
	walk = func(b Block) error {
		for _, st := range b.Steps {
			if st == nil {
				return fmt.Errorf("%s に空のステップ(null)があります", b.Ref())
			}
			for _, inner := range []Block{{st.ID, "then", st.Then}, {st.ID, "else", st.Else}, {st.ID, "do", st.Do}} {
				if err := walk(inner); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(Block{Owner: MainRef, Steps: s.Steps}); err != nil {
		return err
	}
	for _, name := range sortedKeys(s.Functions) {
		f := s.Functions[name]
		if f == nil {
			return fmt.Errorf("関数 %s の中身がありません", name)
		}
		if err := walk(Block{Owner: FuncRef(name), Steps: f.Steps}); err != nil {
			return err
		}
	}
	return nil
}

// Walk はすべてのステップを、それを含むステップの列とともに深さ優先でたどる。
func (s *Scenario) Walk(fn func(*Step, Block)) {
	var walk func(Block)
	walk = func(b Block) {
		for _, st := range b.Steps {
			fn(st, b)
			for _, inner := range st.Blocks() {
				walk(inner)
			}
		}
	}
	walk(Block{Owner: MainRef, Steps: s.Steps})
	for _, name := range sortedKeys(s.Functions) {
		walk(Block{Owner: FuncRef(name), Steps: s.Functions[name].Steps})
	}
}

// Blocks は、すべてのステップの列を Ref で引ける形にする。
func (s *Scenario) Blocks() map[string]Block {
	m := map[string]Block{MainRef: {Owner: MainRef, Steps: s.Steps}}
	for name, f := range s.Functions {
		m[FuncRef(name)] = Block{Owner: FuncRef(name), Steps: f.Steps}
	}
	s.Walk(func(st *Step, _ Block) {
		for _, b := range st.Blocks() {
			m[b.Ref()] = b
		}
	})
	return m
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidIdent は変数名・関数名・ステップの id に使える名前かを返す。
func ValidIdent(s string) bool { return identRe.MatchString(s) }

// JSON はシナリオを整形した JSON にする。
func (s *Scenario) JSON() []byte {
	b, _ := json.MarshalIndent(s, "", "  ")
	return b
}

// Package agent は、LLM にツールを使わせながら答えを出させる繰り返し。
//
// ツールの定義は最初に渡さず、名前だけを伝える。LLM は load_tools で定義を読み、
// 読んだツールだけが以後の呼び出しで使えるようになる(コンテキストを節約するため)。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/text"
)

// Tool はエージェントが使えるツール。
type Tool struct {
	Name        string
	Description string
	// Guide はツールを使うのに要る説明(シナリオの書き方など)。同じ Guide を持つツールの定義を初めて読んだときに一度だけ渡す。
	Guide  string
	Schema map[string]any
	// Run はツールを実行し、LLM に返す文字列を返す。エラーは LLM に伝えて直させる。
	Run func(ctx context.Context, args json.RawMessage) (string, error)
}

// LoadTools は定義を読むツールの名前。
const LoadTools = "load_tools"

// Agent は 1 つのエージェント。
type Agent struct {
	Client   llm.Client
	Model    string
	System   string
	Tools    []*Tool
	MaxTurns int
}

// ErrTooManyTurns は、決められた回数のうちに答えが出なかったときのエラー。
var ErrTooManyTurns = errors.New("決められた回数のうちに答えが出ませんでした")

func (a *Agent) tool(name string) *Tool {
	for _, t := range a.Tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// system は、使えるツールの名前を足したシステムプロンプト。
func (a *Agent) system() string {
	if len(a.Tools) == 0 {
		return a.System
	}
	var b strings.Builder
	b.WriteString(a.System)
	b.WriteString("\n\n# ツール\n使う前に " + LoadTools + " で定義を読んでください。読んだツールだけが呼べます。\n")
	for _, t := range a.Tools {
		fmt.Fprintf(&b, "- %s\n", t.Name)
	}
	return b.String()
}

// loaded は、会話の中で定義を読んだツールの名前。答えがまだ会話にない load_tools の呼び出しは数えない
// (答えは、呼び出しのすぐあとに続くツールの結果だけを見る。呼び出しの ID を答えごとに使い回すサーバーがあるため)。
func loaded(history []llm.Message) []string {
	var names []string
	for i, m := range history {
		answered := map[string]bool{}
		for _, r := range history[i+1:] {
			if r.Role != "tool" {
				break
			}
			answered[r.ToolCallID] = true
		}
		for _, c := range m.ToolCalls {
			if c.Name != LoadTools || !answered[c.ID] {
				continue
			}
			var args loadArgs
			if json.Unmarshal(c.Args, &args) == nil {
				names = append(names, args.Names...)
			}
		}
	}
	return names
}

func (a *Agent) activeTools(history []llm.Message) []llm.Tool {
	if len(a.Tools) == 0 {
		return nil
	}
	tools := []llm.Tool{{Name: LoadTools, Description: "ツールの定義を読み、呼べるようにする", Schema: loadSchema}}
	names := loaded(history)
	sort.Strings(names)
	for _, n := range slices.Compact(names) {
		if t := a.tool(n); t != nil {
			tools = append(tools, llm.Tool{Name: t.Name, Description: t.Description, Schema: t.Schema})
		}
	}
	return tools
}

type loadArgs struct {
	Names []string `json:"names" jsonschema:"定義を読むツールの名前"`
}

var loadSchema = SchemaFor[loadArgs]()

func (a *Agent) loadTools(history []llm.Message, args json.RawMessage) string {
	var req loadArgs
	if err := json.Unmarshal(args, &req); err != nil {
		return "引数を読めません: " + err.Error()
	}
	// 渡した説明は、会話に残っている load_tools の結果にあるもの(古い発言を捨てたら、また渡す)。
	given := map[string]bool{}
	for _, m := range history {
		if m.Role != "tool" || m.ToolName != LoadTools {
			continue
		}
		for _, t := range a.Tools {
			if t.Guide != "" && !given[t.Guide] && strings.Contains(m.Text, t.Guide) {
				given[t.Guide] = true
			}
		}
	}
	var out []map[string]any
	var unknown, guides []string
	for _, n := range req.Names {
		t := a.tool(n)
		if t == nil {
			unknown = append(unknown, n)
			continue
		}
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema})
		if t.Guide != "" && !given[t.Guide] {
			given[t.Guide] = true
			guides = append(guides, t.Guide)
		}
	}
	return strings.Join(append([]string{JSON(map[string]any{"loaded": out, "unknown": unknown})}, guides...), "\n\n")
}

// RunStructured はツールを使い終えたあと、schema の形の JSON で答え直させる。答えの JSON を返す。
func (a *Agent) RunStructured(ctx context.Context, history []llm.Message, schema map[string]any) ([]llm.Message, string, error) {
	history, _, err := a.Run(ctx, history)
	if err != nil {
		return history, "", err
	}
	history = append(history, llm.Message{Role: "user", Text: "ここまでの結果を、指定の形の JSON で答えてください。"})
	// システムプロンプトは Run と同じにする(会話のキャッシュを使えるように)。ツールを呼んだら下でエラーにする。
	res, err := a.Client.Chat(ctx, llm.Request{Model: a.Model, System: a.system(), Messages: history, JSONSchema: schema,
		Tools: a.activeTools(history), NoToolCalls: true})
	if err != nil {
		return history, "", err
	}
	if len(res.ToolCalls) > 0 {
		return history, "", errors.New("LLM が、JSON で答える代わりにツールを呼ぼうとしました")
	}
	return history, res.Text, nil
}

// Run は、history に続けて答えが出るまで LLM とツールを往復する。足した発言を含む会話と、最後の答えを返す。
func (a *Agent) Run(ctx context.Context, history []llm.Message) ([]llm.Message, string, error) {
	turns := a.MaxTurns
	if turns == 0 {
		turns = 50
	}
	for i := 0; i < turns; i++ {
		res, err := a.Client.Chat(ctx, llm.Request{Model: a.Model, System: a.system(), Messages: history, Tools: a.activeTools(history)})
		if err != nil {
			return history, "", err
		}
		history = append(history, llm.Message{Role: "assistant", Text: res.Text, ToolCalls: res.ToolCalls})
		if len(res.ToolCalls) == 0 {
			return history, res.Text, nil
		}
		for _, call := range res.ToolCalls {
			out := "中止されました" // 中止されたら、残りのツールは呼ばない
			if ctx.Err() == nil {
				out = a.call(ctx, history, call)
			}
			history = append(history, llm.Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Text: out})
		}
	}
	return history, "", ErrTooManyTurns
}

const maxToolResult = 30000

func (a *Agent) call(ctx context.Context, history []llm.Message, call llm.ToolCall) string {
	if call.Name == LoadTools {
		return a.loadTools(history, call.Args)
	}
	t := a.tool(call.Name)
	if t == nil || !slices.Contains(loaded(history), call.Name) {
		return fmt.Sprintf("ツール %s は呼べません。%s で定義を読んでから呼んでください", call.Name, LoadTools)
	}
	out, err := t.Run(ctx, call.Args)
	if err != nil {
		if ctx.Err() != nil {
			return "中止されました"
		}
		out = "エラー: " + err.Error()
	}
	return text.Truncate(out, maxToolResult)
}

// NewTool は、引数を In の形で受け取るツールを作る。引数の JSON Schema は In から作る
// (json タグが名前、jsonschema タグが説明、omitempty のないものが必須)。json.RawMessage は任意の JSON のオブジェクトとする。
func NewTool[In any](name, description string, run func(context.Context, In) (string, error)) *Tool {
	return &Tool{Name: name, Description: description, Schema: SchemaFor[In](),
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var in In
			if len(raw) == 0 {
				raw = []byte("{}")
			}
			if err := json.Unmarshal(raw, &in); err != nil {
				return "", fmt.Errorf("引数を読めません: %w", err)
			}
			return run(ctx, in)
		}}
}

// Enum を持つ文字列の型は、JSON Schema で値をその候補に限る。
type Enum interface{ Enum() []any }

// JSONSchema は T の JSON Schema。json.RawMessage は任意の JSON のオブジェクト、any は任意の値とする。
func JSONSchema[T any]() *jsonschema.Schema {
	types := map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[json.RawMessage](): {Type: "object"},
		reflect.TypeFor[any]():             {},
	}
	addEnums(reflect.TypeFor[T](), types)
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: types})
	if err != nil {
		panic(err) // 引数の型のエラーで、プログラムのエラー
	}
	return s
}

// addEnums は t の中にある Enum の型を types に足す。
func addEnums(t reflect.Type, types map[reflect.Type]*jsonschema.Schema) {
	if _, ok := types[t]; ok {
		return
	}
	if t.Kind() == reflect.Pointer {
		addEnums(t.Elem(), types) // 値のレシーバーの Enum はポインターの型も持つので、先に中を見る
		return
	}
	if t.Implements(reflect.TypeFor[Enum]()) {
		if t.Kind() != reflect.String {
			panic(fmt.Sprintf("Enum の型 %v は文字列にしてください", t)) // プログラムのエラー
		}
		types[t] = &jsonschema.Schema{Type: "string", Enum: reflect.Zero(t).Interface().(Enum).Enum()}
		return
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[Enum]()) {
		panic(fmt.Sprintf("Enum の型 %v の Enum は値のレシーバーで書いてください", t)) // プログラムのエラー
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		addEnums(t.Elem(), types)
	case reflect.Struct:
		types[t] = nil // 循環を止める(For は nil を無視する)
		// 埋め込んだ構造体の項目は、その構造体を調べるときに調べる。
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous || f.Tag.Get("json") == "-" { // スキーマに入らない項目(encoding/json と同じ)
				continue
			}
			addEnums(f.Type, types)
		}
		delete(types, t)
	}
}

// SchemaFor は T の JSON Schema を、LLM に渡す形にしたもの。
func SchemaFor[T any]() map[string]any { return ForLLM(JSONSchema[T]()) }

// ForLLM は JSON Schema を、LLM に渡す形にする。
func ForLLM(s *jsonschema.Schema) map[string]any {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		panic(err)
	}
	simplify(m)
	return m
}

// simplify は、JSON Schema の一部しか受け付けない LLM(Gemini など)に合わせる。
// Go の nil を表す ["null", "array"] のような型の配列を "array" に(*any の ["null"] は型なしに)し、任意の値を表す true のスキーマを {} にする。
func simplify(v any) {
	switch v := v.(type) {
	case map[string]any:
		if ts, ok := v["type"].([]any); ok && len(ts) > 0 && ts[0] == "null" {
			// Go の nil を表す先頭の null を外す(*any の ["null"] は、どんな値でもよいことにする)。
			switch ts = ts[1:]; len(ts) {
			case 0:
				delete(v, "type")
			case 1:
				v["type"] = ts[0]
			default:
				v["type"] = ts
			}
		}
		for _, k := range []string{"items", "additionalProperties"} {
			if v[k] == true {
				v[k] = map[string]any{}
			}
		}
		if props, ok := v["properties"].(map[string]any); ok {
			for k, p := range props {
				if p == true {
					props[k] = map[string]any{}
				}
			}
		}
		for _, x := range v {
			simplify(x)
		}
	case []any:
		for _, x := range v {
			simplify(x)
		}
	}
}

// JSON は値をツールの答えにする。
func JSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "エラー: " + err.Error()
	}
	return string(b)
}

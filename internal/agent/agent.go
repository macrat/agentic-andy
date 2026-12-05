// Package agent は、LLM にツールを使わせながら答えを出させる繰り返し。
//
// ツールの定義は最初に渡さず、名前と一行の説明だけを伝える。LLM は load_tools で定義を読み、
// 読んだツールだけが以後の呼び出しで使えるようになる(コンテキストを節約するため)。
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/macrat/agentic-andy/internal/llm"
)

// Tool はエージェントが使えるツール。
type Tool struct {
	Name        string
	Summary     string
	Description string
	Schema      map[string]any
	// Run はツールを実行し、LLM に返す文字列を返す。誤りは LLM に伝えて直させる。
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
	// OnMessage は、会話に発言が足されるたびに呼ばれる(記録に残すため)。
	OnMessage func(llm.Message)
}

// ErrTooManyTurns は、決められた回数のうちに答えが出なかったときの誤り。
var ErrTooManyTurns = errors.New("決められた回数のうちに答えが出ませんでした")

func (a *Agent) tool(name string) *Tool {
	for _, t := range a.Tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// system は、使えるツールの名前と説明を足したシステムプロンプト。
func (a *Agent) system() string {
	if len(a.Tools) == 0 {
		return a.System
	}
	var b strings.Builder
	b.WriteString(a.System)
	b.WriteString("\n\n# ツール\n使う前に " + LoadTools + " で定義を読んでください。読んだツールだけが呼べます。\n")
	for _, t := range a.Tools {
		fmt.Fprintf(&b, "- %s: %s\n", t.Name, t.Summary)
	}
	return b.String()
}

// loaded は、会話の中で定義を読んだツールの名前。
func loaded(history []llm.Message) []string {
	var names []string
	for _, m := range history {
		for _, c := range m.ToolCalls {
			if c.Name != LoadTools {
				continue
			}
			var args struct{ Names []string }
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
	tools := []llm.Tool{{Name: LoadTools, Description: "ツールの定義を読み、呼べるようにする",
		Schema: Schema(map[string]any{"names": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}}, "names")}}
	names := loaded(history)
	sort.Strings(names)
	for _, n := range slices.Compact(names) {
		if t := a.tool(n); t != nil {
			tools = append(tools, llm.Tool{Name: t.Name, Description: t.Description, Schema: t.Schema})
		}
	}
	return tools
}

func (a *Agent) loadTools(args json.RawMessage) string {
	var req struct{ Names []string }
	if err := json.Unmarshal(args, &req); err != nil {
		return "引数を読めません: " + err.Error()
	}
	var out []map[string]any
	var unknown []string
	for _, n := range req.Names {
		t := a.tool(n)
		if t == nil {
			unknown = append(unknown, n)
			continue
		}
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Schema})
	}
	b, _ := json.Marshal(map[string]any{"loaded": out, "unknown": unknown})
	return string(b)
}

func (a *Agent) add(history []llm.Message, m llm.Message) []llm.Message {
	if a.OnMessage != nil {
		a.OnMessage(m)
	}
	return append(history, m)
}

// RunStructured はツールを使い終えたあと、schema の形の JSON で答え直させる。答えの JSON を返す。
func (a *Agent) RunStructured(ctx context.Context, history []llm.Message, schema map[string]any) ([]llm.Message, string, error) {
	history, _, err := a.Run(ctx, history)
	if err != nil {
		return history, "", err
	}
	history = append(history, llm.Message{Role: "user", Text: "ここまでの結果を、指定の形の JSON で答えてください。"})
	res, err := a.Client.Chat(ctx, llm.Request{Model: a.Model, System: a.System, Messages: history, JSONSchema: schema})
	if err != nil {
		return history, "", err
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
		history = a.add(history, llm.Message{Role: "assistant", Text: res.Text, ToolCalls: res.ToolCalls})
		if len(res.ToolCalls) == 0 {
			return history, res.Text, nil
		}
		for _, call := range res.ToolCalls {
			history = a.add(history, llm.Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Text: a.call(ctx, history, call)})
		}
	}
	return history, "", ErrTooManyTurns
}

const maxToolResult = 30000

func (a *Agent) call(ctx context.Context, history []llm.Message, call llm.ToolCall) string {
	if call.Name == LoadTools {
		return a.loadTools(call.Args)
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
		out = "誤り: " + err.Error()
	}
	if len(out) > maxToolResult {
		out = out[:maxToolResult] + "\n…(長いので省略しました)"
	}
	return out
}

// Schema は JSON Schema の object を組み立てる。props は名前と型の説明、required は必須の名前。
func Schema(props map[string]any, required ...string) map[string]any {
	req := make([]any, len(required))
	for i, r := range required {
		req[i] = r
	}
	return map[string]any{"type": "object", "properties": props, "required": req}
}

// Decode はツールの引数を読む。
func Decode[T any](args json.RawMessage) (T, error) {
	var v T
	if len(args) == 0 {
		args = []byte("{}")
	}
	err := json.Unmarshal(args, &v)
	if err != nil {
		err = fmt.Errorf("引数を読めません: %w", err)
	}
	return v, err
}

// JSON は値をツールの答えにする。
func JSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "誤り: " + err.Error()
	}
	return string(b)
}

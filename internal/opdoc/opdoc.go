// Package opdoc は、シナリオで使える操作を LLM が調べるための一覧と定義。
package opdoc

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
)

type Summary struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// Search は、名前か説明に query の語をすべて含む操作の名前と説明を返す。query が空ならすべて。
func Search(cat engine.Catalog, query string) []Summary {
	words := strings.Fields(strings.ToLower(query))
	out := []Summary{}
	for name, op := range cat {
		text := strings.ToLower(name + " " + op.Summary + " " + op.Doc)
		ok := true
		for _, w := range words {
			if !strings.Contains(text, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, Summary{Name: name, Summary: op.Summary})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type Arg struct {
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Required bool   `json:"required,omitempty"`
	Literal  bool   `json:"fixed,omitempty"`
	Doc      string `json:"doc,omitempty"`
}

type Definition struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Doc     string `json:"doc,omitempty"`
	Args    []Arg  `json:"args"`
	Output  string `json:"output,omitempty"`
	Note    string `json:"note"`
}

// Define は操作の定義。fixed の引数は args に固定の値で、それ以外は args か with(式)で渡す。
func Define(op *engine.Op) Definition {
	d := Definition{Name: op.Name, Summary: op.Summary, Doc: op.Doc, Args: []Arg{},
		Note: "fixed の引数は args に固定の値で書く。それ以外は args に固定の値で書くか、with に jq の式で書く"}
	for _, a := range op.Args {
		t := ""
		if a.Type != nil {
			t = a.Type.String()
		}
		d.Args = append(d.Args, Arg{Name: a.Name, Type: t, Required: a.Required, Literal: a.Literal, Doc: a.Doc})
	}
	if op.Output != nil {
		d.Output = op.Output.String()
	} else if op.Analyze == nil {
		d.Output = scenario.TNull.String()
	}
	return d
}

// MCPLister は、シナリオの MCP サーバーのツールの一覧を返す(LLM のツールで MCP のツールも探せるようにするため)。
type MCPLister func(ctx context.Context, server string) (any, error)

// Tools は、操作を探すツールと定義を読むツール。mcp があれば、MCP サーバーのツールも探せる。
func Tools(cat engine.Catalog, mcp MCPLister) []*agent.Tool {
	props := map[string]any{"query": map[string]any{"type": "string"}}
	desc := "語を含む操作の名前と説明の一覧を返す。query が空ならすべて。"
	if mcp != nil {
		props["mcp_server"] = map[string]any{"type": "string"}
		desc += "mcp_server を渡すと、そのシナリオの MCP サーバーのツールを返す。"
	} else {
		desc += "MCP サーバーのツールは、mcp.tools 操作を使う単発のシナリオで調べる。"
	}
	return []*agent.Tool{
		{Name: "search_operations", Summary: "シナリオで使える操作を探す", Description: desc, Schema: agent.Schema(props),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					Query     string `json:"query"`
					MCPServer string `json:"mcp_server"`
				}](raw)
				if err != nil {
					return "", err
				}
				if args.MCPServer != "" && mcp != nil {
					list, err := mcp(ctx, args.MCPServer)
					return agent.JSON(list), err
				}
				return agent.JSON(Search(cat, args.Query)), nil
			}},
		{Name: "read_operation", Summary: "操作の定義(引数と結果の型)を読む", Description: "操作の名前を渡すと、引数と結果の型を返す。",
			Schema: agent.Schema(map[string]any{"name": map[string]any{"type": "string"}}, "name"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ Name string }](raw)
				if err != nil {
					return "", err
				}
				op, ok := cat[args.Name]
				if !ok {
					return "", fmt.Errorf("操作 %s はありません", args.Name)
				}
				return agent.JSON(Define(op)), nil
			}},
	}
}

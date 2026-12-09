// Package opdoc は、シナリオで使える操作を LLM が調べるための一覧と定義。
package opdoc

import (
	"context"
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
	Name      string `json:"name"`
	Summary   string `json:"summary"`
	Doc       string `json:"doc,omitempty"`
	Args      []Arg  `json:"args"`
	Output    string `json:"output"`
	OutputDoc string `json:"output_doc,omitempty"`
	Note      string `json:"note"`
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
	d.Output, d.OutputDoc = scenario.TNull.String(), op.OutputDoc
	if op.Output != nil {
		d.Output = op.Output.String()
	}
	return d
}

// MCPLister は、シナリオの MCP サーバーのツールの一覧を返す(LLM のツールで MCP のツールも探せるようにするため)。
type MCPLister func(ctx context.Context, server string) (any, error)

type searchArgs struct {
	Query string `json:"query,omitempty" jsonschema:"絞り込むキーワード(空白で区切ると、すべてを含むもの)"`
}

type searchWithMCPArgs struct {
	searchArgs
	MCPServer string `json:"mcp_server,omitempty" jsonschema:"このシナリオの MCP サーバーの名前。渡すと、そのサーバーのツールを返す"`
}

type readArgs struct {
	Name string `json:"name" jsonschema:"操作の名前"`
}

// Tools は、操作を探すツールと定義を読むツール。mcp があれば、MCP サーバーのツールも探せる。
func Tools(cat engine.Catalog, mcp MCPLister) []*agent.Tool {
	const desc = "シナリオで使える操作を探す。語を含む操作の名前と説明の一覧を返す。query が空ならすべて。"
	search := agent.NewTool("search_operations", desc+"MCP サーバーのツールは、mcp.tools 操作を使う単発のシナリオで調べる。",
		func(ctx context.Context, in searchArgs) (string, error) {
			return agent.JSON(Search(cat, in.Query)), nil
		})
	if mcp != nil {
		search = agent.NewTool("search_operations", desc+"mcp_server を渡すと、そのシナリオの MCP サーバーのツールを返す。",
			func(ctx context.Context, in searchWithMCPArgs) (string, error) {
				if in.MCPServer == "" {
					return agent.JSON(Search(cat, in.Query)), nil
				}
				list, err := mcp(ctx, in.MCPServer)
				return agent.JSON(list), err
			})
	}
	return []*agent.Tool{search,
		agent.NewTool("read_operation", "シナリオで使える操作の定義を読む。操作の名前を渡すと、引数と結果の型を返す。",
			func(ctx context.Context, in readArgs) (string, error) {
				op, ok := cat[in.Name]
				if !ok {
					return "", fmt.Errorf("操作 %s はありません", in.Name)
				}
				return agent.JSON(Define(op)), nil
			}),
	}
}

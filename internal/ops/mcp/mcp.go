// Package mcp は、設定した MCP サーバーのツールを呼ぶ操作。
package mcp

import (
	"fmt"

	"github.com/macrat/agentic-andy/internal/op"
)

// Family は MCP の操作。
var Family = op.Family{
	Section: "mcp",
	// SettingsSchema は実装と一緒に決める。
	SettingsSchema: map[string]any{"type": "object"},
	Specs: []*op.Spec{
		{
			Name:   "mcp",
			Output: "ツールの structuredContent。なければ content の配列",
			Effect: true,
			Destination: func(written map[string]any) string {
				return fmt.Sprintf("mcp:%v/%v", written["server"], written["tool"])
			},
			Args: []*op.Arg{
				{Name: "server", Kind: op.Literal, Schema: map[string]any{"type": "string", "minLength": 1}, Description: "設定の MCP サーバーの名前"},
				{Name: "tool", Kind: op.Literal, Schema: map[string]any{"type": "string", "minLength": 1}},
				{Name: "args", Optional: true, Schema: map[string]any{"type": "object"}, Description: "ツールの引数"},
			},
			Run: op.Unimplemented,
		},
	},
}

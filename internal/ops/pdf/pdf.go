// Package pdf は作業フォルダの PDF を読む操作。
package pdf

import "github.com/macrat/agentic-andy/internal/op"

// Family は PDF の操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:   "pdf.text",
			Output: "ページごとの文字列の配列。画像だけのページは空になる",
			Args:   []*op.Arg{{Name: "path", Schema: map[string]any{"type": "string", "minLength": 1}, Description: "作業フォルダからのパス"}},
			Run:    op.Unimplemented,
		},
	},
}

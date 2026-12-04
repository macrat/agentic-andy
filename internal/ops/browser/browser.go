// Package browser は OS に入っているブラウザ(Windows は Edge、ほかは Chrome)を操作する。
// 開けるのはシナリオの origins の中だけで、外へのページ遷移は送る前に止める。
// 開いている URL と Cookie・ストレージを実行ごとに保存し、再開時はそこから開き直す。
package browser

import "github.com/macrat/agentic-andy/internal/op"

var str = map[string]any{"type": "string", "minLength": 1}

func destination(written map[string]any) string {
	if url, ok := written["url"].(string); ok {
		return "browser.open:" + url
	}
	return ""
}

// Family はブラウザの操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:        "browser.open",
			Output:      "null",
			Browser:     true,
			Destination: destination,
			Args:        []*op.Arg{{Name: "url", Schema: str, Description: "開く URL。今のページからの相対でもよい"}},
			Run:         op.Unimplemented,
		},
		{
			Name:    "browser.click",
			Output:  "null",
			Browser: true,
			Effect:  true,
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "クリックする要素の CSS セレクタ"},
				{Name: "fill", Kind: op.Fill, Optional: true, Schema: map[string]any{"type": "string"},
					Description: "クリックの前に入力する、CSS セレクタと値の組。入力と送信を 1 つの操作として記録する。秘密情報は入力するページのオリジンで引く"},
			},
			Run: op.Unimplemented,
		},
		{
			Name:    "browser.read",
			Output:  "all が true なら一致したすべての値の配列、そうでなければ最初の値(なければ null)",
			Browser: true,
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "読む要素の CSS セレクタ"},
				{Name: "attribute", Kind: op.Literal, Optional: true, Schema: str, Description: "省くとテキストを読む"},
				{Name: "all", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "boolean"}},
			},
			Run: op.Unimplemented,
		},
		{
			Name:    "browser.download",
			Output:  "保存したパス",
			Browser: true,
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "クリックするとダウンロードが始まる要素の CSS セレクタ"},
				{Name: "path", Schema: str, Description: "保存する、作業フォルダからのパス"},
			},
			Run: op.Unimplemented,
		},
	},
}

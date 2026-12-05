// Package kv は、タスクや実行をまたいで共有する値を読み書きする操作。前の実行から状態を引き継ぐのに使う。
// 値は名前の付いた置き場(store)にキーで置く。置き場の名前は承認画面に出すので書いたままの文字列にする。
package kv

import (
	"context"

	"github.com/macrat/agentic-andy/internal/op"
)

// storeArg は置き場の名前の引数。
var storeArg = &op.Arg{Name: "store", Kind: op.Literal, Schema: map[string]any{"type": "string", "pattern": "^[a-z0-9][a-z0-9-]*$"},
	Description: "置き場の名前(小文字・数字・ハイフン)。ほかのタスクと同じ名前なら同じ値を共有する。承認画面に出すので書いたままの文字列"}

var keyArg = &op.Arg{Name: "key", Schema: op.NonEmptyString, Description: "値のキー"}

// to は承認画面に出す、読み書きする置き場。
func to(name string) func(map[string]any) string {
	return func(written map[string]any) string {
		s, _ := written["store"].(string)
		return name + ":" + s
	}
}

// Family は共有する値の操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:        "kv.get",
			Traceless:   true,
			Output:      "値。なければ null",
			Args:        []*op.Arg{storeArg, keyArg},
			Destination: to("kv.get"),
			Run: func(ctx context.Context, c *op.Call) (any, error) {
				v, _, err := c.Env.Values.Get(ctx, c.String("store"), c.String("key"))
				return v, err
			},
		},
		{
			Name:        "kv.set",
			Output:      "null",
			Args:        []*op.Arg{storeArg, keyArg, {Name: "value", Description: "置く値。JSON の値なら何でもよい"}},
			Destination: to("kv.set"),
			Run: func(ctx context.Context, c *op.Call) (any, error) {
				return nil, c.Env.Values.Set(ctx, c.String("store"), c.String("key"), c.Args["value"])
			},
		},
		{
			Name:        "kv.delete",
			Output:      "null",
			Args:        []*op.Arg{storeArg, keyArg},
			Destination: to("kv.delete"),
			Run: func(ctx context.Context, c *op.Call) (any, error) {
				return nil, c.Env.Values.Delete(ctx, c.String("store"), c.String("key"))
			},
		},
	},
}

// Package artifact は、作業フォルダのファイルをアーティファクトとして残す操作。
// 作業フォルダは実行が終わると消えるので、シナリオの後にも残したいファイルはこれで保存する。
package artifact

import (
	"context"
	"path"
	"path/filepath"

	"github.com/macrat/agentic-andy/internal/op"
)

// Name はアーティファクトの名前の JSON Schema。フォルダを含まず、どの OS でもファイル名に使えるもの。
var Name = map[string]any{
	"type": "string", "minLength": 1, "maxLength": 200,
	"pattern": `^[^/\\:*?"<>|\x00-\x1f]+$`,
	"not":     map[string]any{"enum": []any{".", ".."}},
}

// Family はアーティファクトの操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:   "artifact.save",
			Output: "保存したアーティファクトの名前",
			Args: []*op.Arg{
				{Name: "path", Schema: op.NonEmptyString, Description: "残すファイルの、作業フォルダからのパス"},
				{Name: "name", Kind: op.Literal, Optional: true, Schema: Name,
					Description: "アーティファクトの名前。承認画面に出すので書いたままの文字列。実行の中で同じ名前は置き換える。省くとファイル名"},
			},
			Destination: func(written map[string]any) string {
				if name, ok := artifactName(written); ok {
					return "artifact.save:" + name
				}
				return ""
			},
			Run: save,
		},
	},
}

// artifactName は引数のアーティファクトの名前。name を省くとファイル名。決まらなければ false。
func artifactName(args map[string]any) (string, bool) {
	if name, ok := args["name"].(string); ok {
		return name, true
	}
	p, ok := args["path"].(string)
	return path.Base(filepath.ToSlash(p)), ok
}

func save(ctx context.Context, c *op.Call) (any, error) {
	name, _ := artifactName(c.Args)
	f, err := c.Env.Workdir.Open(c.String("path"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := c.Env.Artifacts.Save(ctx, name, f); err != nil {
		return nil, err
	}
	return name, nil
}

// Package artifact は、作業フォルダのファイルをアーティファクトとして残す操作と、残したものを作業フォルダに出す操作。
// 作業フォルダは実行が終わると消えるので、実行の後にも残したいファイル(結果や、次の実行に引き継ぐ状態)はこれで保存する。
// 外から渡す入力のファイルも、API でタスクのアーティファクトとして置き、これで読み出す。
package artifact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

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
		{
			Name:      "artifact.load",
			Traceless: true,
			Output:    "作業フォルダに出したファイルのパスの配列。合うものがなければ空",
			Args: []*op.Arg{
				{Name: "pattern", Kind: op.Literal, Schema: op.NonEmptyString, Check: checkPattern,
					Description: "出すアーティファクトの名前。* などのワイルドカード(path.Match)が使える。承認画面に出すので書いたままの文字列。" +
						"同じタスクの前の実行や API で置いたもののうち、名前ごとにいちばん新しいものを出す"},
				{Name: "dir", Optional: true, Schema: op.NonEmptyString, Description: "出す先の、作業フォルダからのフォルダ。省くと作業フォルダの直下"},
			},
			Destination: func(written map[string]any) string {
				p, _ := written["pattern"].(string)
				return "artifact.load:" + p
			},
			Run: load,
		},
	},
}

func checkPattern(v any) error {
	p, _ := v.(string)
	if _, err := path.Match(p, ""); err != nil {
		return fmt.Errorf("名前のパターンが読めません: %w", err)
	}
	if strings.ContainsAny(p, `/\`) {
		return errors.New("アーティファクトの名前にフォルダは含められません")
	}
	return nil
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

func load(ctx context.Context, c *op.Call) (any, error) {
	names, err := c.Env.Artifacts.Find(ctx, c.String("pattern"))
	if err != nil {
		return nil, err
	}
	dir, _ := c.Args["dir"].(string)
	paths := []any{}
	for _, name := range names {
		p := path.Join(dir, name)
		if err := copyOut(ctx, c, name, p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// copyOut は name のアーティファクトを作業フォルダの p に書く。
func copyOut(ctx context.Context, c *op.Call, name, p string) error {
	src, err := c.Env.Artifacts.Open(ctx, name)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := op.MkdirParent(c.Env.Workdir, p); err != nil {
		return err
	}
	dst, err := c.Env.Workdir.Create(p)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

// Package file はシナリオの作業フォルダの中のファイルを読み書きする操作。
// 作業フォルダの外(`..` やシンボリックリンクで抜ける先を含む)には触れない。
// 作業フォルダは実行ごとに一時ファイルのフォルダにでき、実行が終わると消える。残すファイルは artifact.save で保存する。
package file

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sort"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
)

var str = op.NonEmptyString

// Family はファイルの操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:      "file.read",
			Traceless: true,
			Output:    "ファイルの内容",
			Args: []*op.Arg{
				{Name: "path", Schema: str, Description: "作業フォルダからのパス"},
				{Name: "format", Kind: op.Literal, Optional: true,
					Schema:      map[string]any{"enum": []any{"text", "json", "csv"}},
					Description: "省くと text。csv は 1 行目を見出しにした行オブジェクトの配列"},
			},
			Run: read,
		},
		{
			Name:      "file.write",
			Traceless: true,
			Output:    "null",
			Effect:    true,
			Args: []*op.Arg{
				{Name: "path", Schema: str, Description: "作業フォルダからのパス。フォルダがなければ作る"},
				{Name: "content", Description: "文字列はそのまま、それ以外は JSON にして書く"},
				{Name: "append", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "boolean"}},
			},
			Run: write,
		},
		{
			Name:      "file.list",
			Traceless: true,
			Output:    "一致したファイルのパス(区切りは /)の配列",
			Args: []*op.Arg{
				{Name: "pattern", Schema: str, Description: "作業フォルダからの glob。** で下の階層まで探す"},
			},
			Run: list,
		},
		{
			Name:      "file.exists",
			Traceless: true,
			Output:    "true か false",
			Args:      []*op.Arg{{Name: "path", Schema: str}},
			Run:       exists,
		},
	},
}

func read(_ context.Context, c *op.Call) (any, error) {
	data, err := c.Env.Workdir.ReadFile(c.String("path"))
	if err != nil {
		return nil, err
	}
	switch c.Args["format"] {
	case "json":
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		return v, nil
	case "csv":
		return readCSV(data)
	}
	return string(data), nil
}

func readCSV(data []byte) (any, error) {
	r := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	records, err := r.ReadAll()
	if err != nil {
		return nil, err
	}
	rows := []any{}
	if len(records) == 0 {
		return rows, nil
	}
	header := records[0]
	for _, record := range records[1:] {
		row := map[string]any{}
		for i, h := range header {
			row[h] = record[i]
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func write(_ context.Context, c *op.Call) (any, error) {
	p, content := c.String("path"), expr.Text(c.Args["content"])
	root := c.Env.Workdir
	if err := op.MkdirParent(root, p); err != nil {
		return nil, err
	}
	if c.Args["append"] != true {
		return nil, root.WriteFile(p, []byte(content), 0o644)
	}
	f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(content)
	return nil, errors.Join(err, f.Close())
}

func list(_ context.Context, c *op.Call) (any, error) {
	matches, err := doublestar.Glob(c.Env.Workdir.FS(), c.String("pattern"), doublestar.WithFilesOnly(), doublestar.WithFailOnIOErrors())
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	out := make([]any, len(matches))
	for i, m := range matches {
		out[i] = m
	}
	return out, nil
}

func exists(_ context.Context, c *op.Call) (any, error) {
	_, err := c.Env.Workdir.Stat(c.String("path"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

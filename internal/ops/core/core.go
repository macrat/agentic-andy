// Package core は、外へつながらない操作(作業フォルダのファイル、データストア、アーティファクト、待機、チャット画面へのメッセージ)。
package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/macrat/agentic-andy/internal/engine"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

// Ops はこのパッケージの操作。
func Ops() []*engine.Op {
	return []*engine.Op{fileRead, fileWrite, fileList, fileDelete, csvRead, storeGet, storeSet, storeDelete, storeList,
		artifactSave, artifactRead, artifactList, sleep, chatSend}
}

var encodingArg = ArgSpec{Name: "encoding", Type: TString, Literal: true, Doc: `"text"(既定)か "base64"`}

// OpenWork は作業フォルダを開く。os.Root を通すので、../ やシンボリックリンクで外へ出られない。
func OpenWork(c *engine.Call) (*os.Root, error) {
	if c.Env.WorkDir == "" {
		return nil, errors.New("作業フォルダがありません")
	}
	return os.OpenRoot(c.Env.WorkDir)
}

// ReadWork は作業フォルダの p を読む。
func ReadWork(c *engine.Call, p string) ([]byte, error) {
	root, err := OpenWork(c)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(p)
}

// WriteWork は作業フォルダの p にデータを書き、p を返す。フォルダがなければ作る。
func WriteWork(c *engine.Call, p string, data []byte) (string, error) {
	root, err := OpenWork(c)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if dir := path.Dir(p); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return "", err
		}
	}
	return p, root.WriteFile(p, data, 0o600)
}

// CleanPath は作業フォルダの中の相対パスを確かめる。
func CleanPath(p string) (string, error) {
	if p == "" {
		return "", errors.New("パスが空です")
	}
	p = filepath.ToSlash(p)
	if path.IsAbs(p) || filepath.IsAbs(p) || filepath.VolumeName(p) != "" {
		return "", fmt.Errorf("パス %q は作業フォルダの中の相対パスでなければなりません", p)
	}
	clean := path.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("パス %q は作業フォルダの外を指しています", p)
	}
	return clean, nil
}

func decode(data []byte, encoding string) (any, error) {
	switch encoding {
	case "", "text":
		return string(data), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(data), nil
	}
	return nil, fmt.Errorf("encoding %q は使えません", encoding)
}

func encode(content, encoding string) ([]byte, error) {
	switch encoding {
	case "", "text":
		return []byte(content), nil
	case "base64":
		return base64.StdEncoding.DecodeString(content)
	}
	return nil, fmt.Errorf("encoding %q は使えません", encoding)
}

var fileRead = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "file.read",
		Summary: "作業フォルダのファイルを読む",
		Args:    []ArgSpec{{Name: "path", Type: TString, Required: true, Doc: "作業フォルダの中の相対パス"}, encodingArg},
		Output:  TString,
		Analyze: func(c *OpCheck) *Type {
			c.From(c.Pool(PoolFile)...)
			c.From(c.Arg("path").Sources...)
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		p, err := pathArg(args)
		if err != nil {
			return nil, err
		}
		data, err := ReadWork(c, p)
		if err != nil {
			return nil, err
		}
		enc, _ := engine.ArgString(args, "encoding")
		return decode(data, enc)
	},
}

var (
	csvRows    = TArray(TMap(TString))
	csvRecords = TArray(TArray(TString))
)

var csvRead = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "csv.read",
		Summary: "作業フォルダの CSV ファイル(UTF-8)を読む。既定では 1 行目を見出しとして、見出しをキーにしたオブジェクトの配列を返す",
		Doc: `header を false にすると、1 行目も含めて、行ごとの文字列の配列を返す。引用符で囲んだ値(カンマや改行を含む値)も読める。` +
			`先頭の BOM は除く。見出しが空の列は、列の番号(1 から)をキーにする。同じキーになる列は、あとの列のキーの末尾に _ を足す。見出しのある CSV で、列の数が見出しと違う行があれば失敗する。CSV を書くときは、jq の @csv で行を作って file.write か artifact.save で書く。`,
		Args: []ArgSpec{{Name: "path", Type: TString, Required: true, Doc: "作業フォルダの中の相対パス"},
			{Name: "header", Type: TBool, Literal: true, Doc: "1 行目を見出しにするか(既定 true)"}},
		Output:    Union(csvRows, csvRecords),
		OutputDoc: "header が true(既定)なら見出しをキーにしたオブジェクトの配列、false なら文字列の配列の配列",
		Analyze: func(c *OpCheck) *Type {
			c.From(c.Pool(PoolFile)...)
			c.From(c.Arg("path").Sources...)
			if h, ok := c.Lit("header").(bool); ok && !h {
				return csvRecords
			}
			return csvRows
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		p, err := pathArg(args)
		if err != nil {
			return nil, err
		}
		data, err := ReadWork(c, p)
		if err != nil {
			return nil, err
		}
		header, ok := args["header"].(bool)
		return parseCSV(data, header || !ok)
	},
}

// parseCSV は CSV を読む。header なら 1 行目を見出しにしたオブジェクトの配列、でなければ文字列の配列の配列。
func parseCSV(data []byte, header bool) (any, error) {
	data = bytes.TrimPrefix(data, []byte("\uFEFF"))
	if !utf8.Valid(data) {
		return nil, errors.New("CSV が UTF-8 ではありません(Excel なら「CSV UTF-8」の形式で保存してください)")
	}
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true // 引用符で囲んでいない値の中の " (5" のねじ、など)はそのまま読む
	var head []string
	out := []any{}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("CSV を読めません: %w", err)
		}
		switch {
		case !header:
			row := make([]any, len(rec))
			for i, v := range rec {
				row[i] = v
			}
			out = append(out, row)
		case head == nil:
			head = csvHead(rec)
		case len(rec) != len(head):
			line, _ := r.FieldPos(0)
			return nil, fmt.Errorf("CSV の %d 行目の列の数(%d)が、見出しの列の数(%d)と違います", line, len(rec), len(head))
		default:
			row := map[string]any{}
			for i, v := range rec {
				row[head[i]] = v
			}
			out = append(out, row)
		}
	}
}

// csvHead は見出しの行からキーを作る。見出しのない列は列の番号(1 から)にし、ほかの列と同じキーには _ を足す。
func csvHead(rec []string) []string {
	head := slices.Clone(rec)
	for i, h := range head {
		if h == "" {
			h = strconv.Itoa(i + 1)
		}
		for slices.Contains(head[:i], h) || h != rec[i] && slices.Contains(rec[i+1:], h) {
			h += "_"
		}
		head[i] = h
	}
	return head
}

func pathArg(args map[string]any) (string, error) {
	p, err := engine.ArgString(args, "path")
	if err != nil {
		return "", err
	}
	return CleanPath(p)
}

var fileWrite = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "file.write",
		Summary: "作業フォルダにファイルを書く",
		Args: []ArgSpec{{Name: "path", Type: TString, Required: true, Doc: "作業フォルダの中の相対パス"},
			{Name: "content", Type: TString, Required: true}, encodingArg},
		Output: TString,
		Analyze: func(c *OpCheck) *Type {
			c.AddPool(PoolFile, c.Args("content", "path").Sources)
			c.From(c.Arg("path").Sources...)
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		p, err := pathArg(args)
		if err != nil {
			return nil, err
		}
		content, err := engine.ArgString(args, "content")
		if err != nil {
			return nil, err
		}
		enc, _ := engine.ArgString(args, "encoding")
		data, err := encode(content, enc)
		if err != nil {
			return nil, err
		}
		return WriteWork(c, p, data)
	},
}

var fileList = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "file.list",
		Summary: "作業フォルダのファイルの一覧(相対パス)",
		Args:    []ArgSpec{{Name: "pattern", Type: TString, Doc: `パスに当てはめるパターン(例: "downloads/*.pdf")。省略するとすべて`}},
		Output:  TArray(TString),
		Analyze: func(c *OpCheck) *Type {
			c.From(c.Pool(PoolFile)...)
			c.From(c.Arg("pattern").Sources...)
			if p, ok := c.LitString("pattern"); ok {
				if _, err := path.Match(p, ""); err != nil {
					c.Errorf("pattern %q は正しいパターンではありません", p)
				}
			}
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		pattern, err := engine.ArgString(args, "pattern")
		if err != nil {
			return nil, err
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return nil, fmt.Errorf("pattern %q は正しいパターンではありません", pattern)
		}
		root, err := OpenWork(c)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		out := []any{}
		err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return err
			}
			if pattern != "" {
				if ok, _ := path.Match(pattern, p); !ok { // パターンは先に確かめた
					return nil
				}
			}
			out = append(out, p)
			return nil
		})
		return out, err
	},
}

var fileDelete = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "file.delete",
		Summary: "作業フォルダのファイルを消す",
		Args:    []ArgSpec{{Name: "path", Type: TString, Required: true}},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		p, err := pathArg(args)
		if err != nil {
			return nil, err
		}
		root, err := OpenWork(c)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		return nil, root.Remove(p)
	},
}

var keyArg = ArgSpec{Name: "key", Type: TString, Required: true}

var storeGet = &engine.Op{
	OpSpec: &OpSpec{
		Name:      "store.get",
		Summary:   "全タスク共通のデータストアから値を読む。なければ null",
		Output:    TUnknown,
		OutputDoc: "保存した値。なければ null",
		Args:      []ArgSpec{keyArg},
		Analyze: func(c *OpCheck) *Type {
			c.Read(SrcStore, TUnknown)
			c.From(c.Arg("key").Sources...)
			return TUnknown
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		key, err := keyOf(args)
		if err != nil {
			return nil, err
		}
		v, _, err := c.Env.Services.StoreGet(key)
		return v, err
	},
}

func keyOf(args map[string]any) (string, error) {
	k, err := engine.ArgString(args, "key")
	if err == nil && k == "" {
		err = errors.New("key が空です")
	}
	return k, err
}

var storeSet = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "store.set",
		Summary: "全タスク共通のデータストアに値を書く。タスクや実行をまたいで状態を引き継ぐのに使う",
		Args:    []ArgSpec{keyArg, {Name: "value", Required: true, Doc: "JSON の値"}},
		Analyze: func(c *OpCheck) *Type {
			c.Send(DestStore, c.Args("key", "value"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		key, err := keyOf(args)
		if err != nil {
			return nil, err
		}
		if err := c.Env.Services.StoreSet(key, args["value"]); err != nil {
			return nil, err
		}
		c.Sent(DestStore, "キー "+key+" に書きました")
		return nil, nil
	},
}

var storeDelete = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "store.delete",
		Summary: "全タスク共通のデータストアから値を消す",
		Args:    []ArgSpec{keyArg},
		Analyze: func(c *OpCheck) *Type {
			c.Send(DestStore, c.Arg("key"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		key, err := keyOf(args)
		if err != nil {
			return nil, err
		}
		if err := c.Env.Services.StoreDelete(key); err != nil {
			return nil, err
		}
		c.Sent(DestStore, "キー "+key+" を消しました")
		return nil, nil
	},
}

var storeList = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "store.list",
		Summary: "全タスク共通のデータストアのキーの一覧",
		Output:  TArray(TString),
		Args:    []ArgSpec{{Name: "prefix", Type: TString, Doc: "この文字列で始まるキーだけ"}},
		Analyze: func(c *OpCheck) *Type {
			c.Read(SrcStore, TArray(TString))
			return TArray(TString)
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		prefix, err := engine.ArgString(args, "prefix")
		if err != nil {
			return nil, err
		}
		keys, err := c.Env.Services.StoreList(prefix)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = k
		}
		return out, err
	},
}

var artifactSave = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "artifact.save",
		Summary: "ファイルをアーティファクトとして残す(作業フォルダは実行が終わると消える)",
		Doc:     "path(作業フォルダのファイル。PDF などもそのまま残す)か content(文字列。encoding で読み方を決める)のどちらかを渡す。同じ名前があれば上書きする。",
		Args: []ArgSpec{{Name: "name", Type: TString, Required: true, Doc: `アーティファクトの名前(例: "reports/2026-12.pdf")`},
			{Name: "path", Type: TString, Doc: "作業フォルダの中の相対パス"},
			{Name: "content", Type: TString}, encodingArg},
		Analyze: func(c *OpCheck) *Type {
			if c.Has("path") == c.Has("content") {
				c.Errorf("path か content のどちらか一方を渡してください")
			}
			data := c.Args("name", "content", "path")
			if c.Has("path") {
				data.Sources = append(data.Sources, c.Pool(PoolFile)...)
			}
			c.Send(DestArtifact, Value{Type: TString, Sources: data.Sources})
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		name, err := ArtifactName(args)
		if err != nil {
			return nil, err
		}
		var data []byte
		if _, ok := args["path"]; ok {
			p, err := pathArg(args)
			if err != nil {
				return nil, err
			}
			if data, err = ReadWork(c, p); err != nil {
				return nil, err
			}
		} else {
			content, err := engine.ArgString(args, "content")
			if err != nil {
				return nil, err
			}
			enc, _ := engine.ArgString(args, "encoding")
			if data, err = encode(content, enc); err != nil {
				return nil, err
			}
		}
		if err := c.Env.Services.ArtifactSave(name, data); err != nil {
			return nil, err // 失敗したら前のものが残っている
		}
		c.Sent(DestArtifact, name+" を残しました")
		return nil, nil
	},
}

// ArtifactName はアーティファクトの名前を確かめる。
func ArtifactName(args map[string]any) (string, error) {
	name, err := engine.ArgString(args, "name")
	if err != nil {
		return "", err
	}
	return CleanPath(name)
}

var artifactRead = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "artifact.read",
		Summary: "アーティファクトを読む。path を渡すと作業フォルダに書き出してそのパスを返す。なければ失敗する(あるかは artifact.list で調べる)",
		Args: []ArgSpec{{Name: "name", Type: TString, Required: true},
			{Name: "path", Type: TString, Doc: "書き出す先(作業フォルダの中の相対パス)"}, encodingArg},
		Output: TString,
		Analyze: func(c *OpCheck) *Type {
			c.Read(SrcArtifact, TString)
			c.From(c.Arg("name").Sources...) // どのアーティファクトを読むか
			if c.Has("path") {
				c.AddPool(PoolFile, append([]string{SrcArtifact}, c.Arg("name").Sources...))
				c.From(c.Arg("path").Sources...)
			}
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		name, err := ArtifactName(args)
		if err != nil {
			return nil, err
		}
		data, err := c.Env.Services.ArtifactRead(name)
		if err != nil {
			return nil, err
		}
		if _, ok := args["path"]; ok {
			p, err := pathArg(args)
			if err != nil {
				return nil, err
			}
			return WriteWork(c, p, data)
		}
		enc, _ := engine.ArgString(args, "encoding")
		return decode(data, enc)
	},
}

var artifactInfoType = TArray(TObject(map[string]*Type{"name": TString, "size": TNumber, "savedAt": TString}))

var artifactList = &engine.Op{
	OpSpec: &OpSpec{
		Name:      "artifact.list",
		Summary:   "アーティファクトの一覧",
		Output:    artifactInfoType,
		OutputDoc: "name は名前、size はバイト数、savedAt は保存した日時(RFC 3339)",
		Args:      []ArgSpec{{Name: "prefix", Type: TString}},
		Analyze: func(c *OpCheck) *Type {
			c.Read(SrcArtifact, artifactInfoType)
			return artifactInfoType
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		prefix, err := engine.ArgString(args, "prefix")
		if err != nil {
			return nil, err
		}
		list, err := c.Env.Services.ArtifactList(prefix)
		if err != nil {
			return nil, err
		}
		sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
		out := make([]any, len(list))
		for i, a := range list {
			out[i] = map[string]any{"name": a.Name, "size": float64(a.Size), "savedAt": a.SavedAt.Format(time.RFC3339)}
		}
		return out, nil
	},
}

var sleep = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "time.sleep",
		Summary: "指定した時間だけ待ってから続ける。待っている間はアプリを終了しても、次に起動したときに続きから再開する",
		Doc:     "seconds(秒数)か until(RFC 3339 の日時)のどちらかを渡す。",
		Args:    []ArgSpec{{Name: "seconds", Type: TNumber}, {Name: "until", Type: TString}},
		Analyze: func(c *OpCheck) *Type {
			if c.Has("seconds") == c.Has("until") {
				c.Errorf("seconds か until のどちらか一方を渡してください")
			}
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		var until time.Time
		if s, ok := args["until"]; ok {
			str, _ := s.(string)
			t, err := time.Parse(time.RFC3339, str)
			if err != nil {
				return nil, fmt.Errorf("until を RFC 3339 の日時として読めません: %w", err)
			}
			until = t
		} else {
			sec, err := engine.ArgNumber(args, "seconds", 0)
			if err != nil {
				return nil, err
			}
			until = time.Now().Add(time.Duration(sec * float64(time.Second)))
		}
		if !until.After(time.Now()) {
			return nil, nil
		}
		return nil, &engine.ErrWait{Until: until}
	},
}

var chatSend = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "chat.send",
		Summary: "アプリのチャット画面にメッセージを送る(結果の報告など)。Markdown で書ける",
		Args:    []ArgSpec{{Name: "text", Type: TString, Required: true}},
		Analyze: func(c *OpCheck) *Type {
			c.Chat()
			return TNull
		},
	},
	Sends: true, // 再開で同じメッセージを二度出さない
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		text, err := engine.ArgString(args, "text")
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(text) == "" {
			return nil, errors.New("text が空です")
		}
		if err := c.Env.Services.PostChat(c.Env.TaskID, text); err != nil {
			return nil, err
		}
		c.Sent(DestChat, "チャットに送りました")
		return nil, nil
	},
}

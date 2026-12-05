package investigate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/ops/llm"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// chunk は、ページや記録の長い値を LLM に一度に見せる長さ(文字数)。
const chunk = 20000

// journalBudget は、はじめに見せる記録の長さの合計の上限(文字数)。超えた分はキーだけを見せる。
const journalBudget = 30000

// journalValue は、はじめに見せる記録の 1 つの値の長さの上限(文字数)。
const journalValue = 2000

// Investigator は LLM に失敗を調べさせる。
type Investigator struct {
	Secrets secrets.Store
}

const system = `あなたは Agentic Andy の調査係です。Agentic Andy は、AI が作った JSON のシナリオを、スケジュールで決まった時刻に動かすツールです。
シナリオの実行が失敗したので、原因を調べ、直し方を決めてください。シナリオを見ているのは、プログラムを書かない人です。

材料: 失敗したタスクのシナリオと引数、エラー(path はシナリオの中で止まったステップの位置)、ステップごとの結果の記録、経過、失敗したときに開いていたページ。
長い値は途中で切ってあります。続きは read_page と read_journal で読めます。実行の作業フォルダのファイルは list_files と read_file で読めます。

調べ終えたら、report を 1 度だけ呼んで結果を渡してください。action は次のどれかです。
- edit: タスクを直せば直る(例: サイトの作りが変わってセレクタが合わなくなった、シナリオの論理の誤り)。proposal に直したタスク全体({"trigger"?, "scenario"})を入れる。
- retry: 一時的な失敗(通信の切断、サイトの一時的な不調など)なので、そのまま続きから動かし直せば済む見込み。
- manual: 人が何かをする必要がある(秘密情報や設定を入れる、サイトの側の問題を確かめる、動いたか分からない操作が実際に動いたかを確かめるなど)。

直したタスクの決まり:
- 書き方は read_schema で読めるタスクの JSON Schema に従う。report が誤りを返したら、直してもう一度 report を呼ぶ。
- 原因を直すのに要るところだけを変え、ほかは今の承認済みのタスクのまま残す。trigger も残す。
- 読むところ・送る先・origins を広げるのは、原因を直すのにどうしても要るときだけにする。直したタスクは人が承認してから動く。
- ページの HTML から、ただ 1 つの要素に決まるセレクタを選ぶ。

cause と fix は、プログラムを書かない人が読んで分かる日本語で、短く書いてください。fix には、edit なら何をどう直したか、retry なら動かし直してよい理由、manual なら人がすべきことを書きます。`

// Run は失敗を調べる。
func (i Investigator) Run(ctx context.Context, in Input) (Report, error) {
	var report *Report
	agent := llm.Agent{Settings: in.Settings, Secrets: i.Secrets}
	tools := []llm.Tool{
		{
			Name:        "report",
			Description: "調べた結果を渡す。最後に 1 度だけ呼ぶ。誤りがあれば理由を返すので、直してもう一度呼ぶ",
			Schema: map[string]any{
				"type": "object", "required": []any{"cause", "fix", "action"},
				"properties": map[string]any{
					"cause":    map[string]any{"type": "string", "description": "失敗の原因"},
					"fix":      map[string]any{"type": "string", "description": "直し方"},
					"action":   map[string]any{"enum": []any{string(Edit), string(Retry), string(Manual)}},
					"proposal": map[string]any{"type": "object", "description": "action が edit のときだけ、直したタスク全体"},
				},
			},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				r, err := i.accept(in, args)
				if err != nil {
					return nil, err
				}
				report = &r
				return "受け取りました。これで調査は終わりです。", nil
			},
		},
		{
			Name:        "read_schema",
			Description: "タスクの JSON Schema を読む。直したタスクを書く前に読む",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				return in.Schema, nil
			},
		},
		{
			Name:        "read_page",
			Description: fmt.Sprintf("失敗したときに開いていたもの(name)の様子を、offset 文字目から %d 文字読む", chunk),
			Schema:      pagingSchema("name"),
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				name, offset, err := paging(args, "name")
				if err != nil {
					return nil, err
				}
				page, ok := in.Pages[name]
				if !ok {
					return nil, fmt.Errorf("%s はありません。あるのは %s です", name, strings.Join(slices.Sorted(maps.Keys(in.Pages)), ", "))
				}
				return slice(page, offset), nil
			},
		},
		{
			Name:        "list_files",
			Description: "実行の作業フォルダのファイルを、パスと大きさ(バイト)で並べる",
			Schema:      map[string]any{"type": "object", "properties": map[string]any{}},
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				return listFiles(in.Files)
			},
		},
		{
			Name:        "read_file",
			Description: fmt.Sprintf("実行の作業フォルダのファイル(path)を、文章として offset 文字目から %d 文字読む", chunk),
			Schema:      pagingSchema("path"),
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				name, offset, err := paging(args, "path")
				if err != nil {
					return nil, err
				}
				return readFile(in.Files, name, offset)
			},
		},
		{
			Name:        "read_journal",
			Description: fmt.Sprintf("記録の key の値(JSON)を、offset 文字目から %d 文字読む", chunk),
			Schema:      pagingSchema("key"),
			Run: func(ctx context.Context, args json.RawMessage) (any, error) {
				key, offset, err := paging(args, "key")
				if err != nil {
					return nil, err
				}
				v, ok := in.Journal[key]
				if !ok {
					return nil, fmt.Errorf("記録に %s はありません", key)
				}
				return slice(string(v), offset), nil
			},
		},
	}
	_, err := agent.Run(ctx, system, []llm.Turn{{Role: llm.User, Text: material(in)}}, tools)
	if err != nil {
		return Report{}, err
	}
	if report == nil {
		return Report{}, errors.New("調査係が結果を渡さずに終わりました")
	}
	return *report, nil
}

// accept は report の引数を読んで確かめる。
func (i Investigator) accept(in Input, args json.RawMessage) (Report, error) {
	var r Report
	if err := json.Unmarshal(args, &r); err != nil {
		return r, fmt.Errorf("引数が読めません: %w", err)
	}
	r.Cause, r.Fix = strings.TrimSpace(r.Cause), strings.TrimSpace(r.Fix)
	if r.Cause == "" || r.Fix == "" {
		return r, errors.New("cause と fix を書いてください")
	}
	switch r.Action {
	case Edit:
		if in.Current == nil {
			return r, errors.New("タスクが消されているので edit にはできません。manual か retry にしてください")
		}
		if len(r.Proposal) == 0 || string(r.Proposal) == "null" {
			return r, errors.New("edit なら proposal に直したタスク全体を入れてください")
		}
		if err := in.Check(r.Proposal); err != nil {
			return r, fmt.Errorf("直したタスクに誤りがあります(位置はタスクの JSON の中): %w", err)
		}
	case Retry, Manual:
		r.Proposal = nil
	default:
		return r, errors.New("action は edit・retry・manual のどれか")
	}
	return r, nil
}

func pagingSchema(name string) map[string]any {
	return map[string]any{
		"type": "object", "required": []any{name},
		"properties": map[string]any{
			name:     map[string]any{"type": "string"},
			"offset": map[string]any{"type": "integer", "minimum": 0},
		},
	}
}

func paging(args json.RawMessage, name string) (string, int, error) {
	var v map[string]any
	if err := json.Unmarshal(args, &v); err != nil {
		return "", 0, fmt.Errorf("引数が読めません: %w", err)
	}
	s, _ := v[name].(string)
	offset, _ := v["offset"].(float64)
	if offset < 0 {
		return "", 0, errors.New("offset は 0 以上")
	}
	return s, int(offset), nil
}

// slice は text の offset 文字目から chunk 文字を、続きがあればその位置を添えて返す。
func slice(text string, offset int) string {
	r := []rune(text)
	if offset >= len(r) {
		return fmt.Sprintf("(全 %d 文字で、ここから先はありません)", len(r))
	}
	end := min(offset+chunk, len(r))
	out := string(r[offset:end])
	if end < len(r) {
		out += fmt.Sprintf("\n(全 %d 文字のうち %d 文字目まで。続きは offset %d から)", len(r), end, end)
	}
	return out
}

// head は text の先頭 n 文字を、切ったならそう添えて返す。
func head(text string, n int) string {
	r := []rune(text)
	if len(r) <= n {
		return text
	}
	return string(r[:n]) + fmt.Sprintf("…(全 %d 文字のうち先頭 %d 文字)", len(r), n)
}

// material は調査の材料を 1 つの文章にする。
func material(in Input) string {
	var b strings.Builder
	section := func(title, body string) {
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", title, body)
	}
	section("タスク", in.Task)
	section("エラー", indent(in.Error))
	section("実行したシナリオ", indent(in.Scenario))
	section("引数", indent(in.Params))
	switch {
	case in.Current == nil:
		section("今の承認済みのタスク", "消されています。直したタスクは出せません。")
	default:
		section("今の承認済みのタスク(直すときはこれを元にする)", indent(in.Current))
	}
	var journal strings.Builder
	budget := journalBudget
	for _, key := range slices.Sorted(maps.Keys(in.Journal)) {
		v := head(string(in.Journal[key]), journalValue)
		if budget -= len([]rune(v)); budget < 0 {
			fmt.Fprintf(&journal, "- %s: (read_journal で読める)\n", key)
			continue
		}
		fmt.Fprintf(&journal, "- %s: %s\n", key, v)
	}
	if journal.Len() == 0 {
		journal.WriteString("(なし)")
	}
	section("記録(ステップの結果。キーはステップの id と、繰り返しの回)", journal.String())
	var events strings.Builder
	for _, e := range in.Events {
		events.WriteString(string(e) + "\n")
	}
	section("経過", events.String())
	if len(in.Pages) == 0 {
		section("失敗したときに開いていたもの", "(なし)")
	}
	for _, name := range slices.Sorted(maps.Keys(in.Pages)) {
		section("失敗したときに開いていたもの: "+name, slice(in.Pages[name], 0))
	}
	return b.String()
}

func indent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "(なし)"
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(out)
}

// maxFiles は list_files で並べるファイルの数の上限。
const maxFiles = 200

// maxRead は read_file で読むファイルの大きさの上限(バイト)。
const maxRead = 1 << 20

func listFiles(files fs.FS) (string, error) {
	if files == nil {
		return "作業フォルダはありません", nil
	}
	var b strings.Builder
	n := 0
	err := fs.WalkDir(files, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if n++; n > maxFiles {
			return fs.SkipAll
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s\t%d\n", p, info.Size())
		return nil
	})
	if err != nil {
		return "", err
	}
	if n > maxFiles {
		fmt.Fprintf(&b, "(ほかにもあります。先頭 %d 件)\n", maxFiles)
	}
	if n == 0 {
		return "作業フォルダは空です", nil
	}
	return b.String(), nil
}

func readFile(files fs.FS, name string, offset int) (string, error) {
	if files == nil {
		return "", errors.New("作業フォルダはありません")
	}
	f, err := files.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRead+1))
	if err != nil {
		return "", err
	}
	note := ""
	if len(data) > maxRead {
		data, note = data[:maxRead], fmt.Sprintf("(先頭 %d バイトだけを読んでいます)\n", maxRead)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("文章ではないファイルです(先頭: %q)", data[:min(len(data), 16)]), nil
	}
	return note + slice(strings.ToValidUTF8(string(data), ""), offset), nil
}

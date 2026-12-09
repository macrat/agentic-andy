package core_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

func catalog() engine.Catalog { return engine.Catalog{}.Add(core.Ops()...) }

// run は作業フォルダに files を置いてシナリオを実行する。
func run(t *testing.T, src string, files map[string]string) engine.Outcome {
	t.Helper()
	s := testutil.Parse(t, src)
	m, _ := testutil.Machine(t, s, catalog(), testutil.NewServices())
	for name, body := range files {
		p := filepath.Join(m.Env.WorkDir, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m.Run(t.Context())
}

func TestCSVRead(t *testing.T) {
	csv := "\uFEFFsku,qty,note\r\nA-1,2,\"箱, 大\"\r\nB-2,5,\"2 行\nの備考\"\r\n"
	out := run(t, `{"steps": [
		{"id": "rows", "op": "csv.read", "args": {"path": "order.csv"}, "as": "rows"},
		{"id": "raw", "op": "csv.read", "args": {"path": "order.csv", "header": false}, "as": "raw"}
	], "output": "{qty: ($rows | map(.qty | tonumber) | add), first: $rows[0], head: $raw[0]}"}`, map[string]string{"order.csv": csv})
	want := map[string]any{"qty": 7.0, "first": map[string]any{"sku": "A-1", "qty": "2", "note": "箱, 大"}, "head": []any{"sku", "qty", "note"}}
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, want) {
		t.Fatalf("%+v", out)
	}

	empty := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "e.csv"}, "as": "rows"}], "output": "$rows"}`,
		map[string]string{"e.csv": "sku,qty\n"})
	if empty.Status != engine.Succeeded || !reflect.DeepEqual(empty.Output, []any{}) {
		t.Fatalf("見出しだけの CSV: %+v", empty)
	}

	// 表計算ソフトが書き出す、後ろに見出しのない列がある CSV も読める。
	blank := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "s.csv"}, "as": "rows"}], "output": "$rows[0]"}`,
		map[string]string{"s.csv": "name,amount,,\na,1,,\n"})
	if blank.Status != engine.Succeeded || !reflect.DeepEqual(blank.Output, map[string]any{"name": "a", "amount": "1", "3": "", "4": ""}) {
		t.Fatalf("見出しのない列: %+v", blank)
	}
	clash := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "c.csv"}, "as": "rows"}], "output": "$rows[0]"}`,
		map[string]string{"c.csv": "a,b,,3\n1,2,x,y\n"})
	if clash.Status != engine.Succeeded || !reflect.DeepEqual(clash.Output, map[string]any{"a": "1", "b": "2", "3_": "x", "3": "y"}) {
		t.Fatalf("見出しの番号と同じ見出し: %+v", clash)
	}

	// 同じ見出しの列と、引用符で囲んでいない値の中の " も読める。
	dup := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "d.csv"}, "as": "rows"}], "output": "$rows[0]"}`,
		map[string]string{"d.csv": "sku,備考,備考_,備考\nA-1,5\" ねじ,x,y\n"})
	if dup.Status != engine.Succeeded || !reflect.DeepEqual(dup.Output, map[string]any{"sku": "A-1", "備考": "5\" ねじ", "備考_": "x", "備考__": "y"}) {
		t.Fatalf("同じ見出し: %+v", dup)
	}

	// 列の数が違う行は、ファイルの行の番号を示して失敗する(前の値の中の改行も数える)。
	bad := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "b.csv"}}]}`, map[string]string{"b.csv": "sku,qty\nA-1,\"1\n2\"\nB-2\n"})
	if bad.Status != engine.Failed || !strings.Contains(bad.Error, "4 行目の列の数") {
		t.Fatalf("列の数が違う行で失敗しません: %+v", bad)
	}
	sjis := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "j.csv"}}]}`, map[string]string{"j.csv": "\x95\x69\x94\xd4\n"})
	if sjis.Status != engine.Failed || !strings.Contains(sjis.Error, "UTF-8 ではありません") {
		t.Fatalf("UTF-8 でない CSV: %+v", sjis)
	}

	// header の有無で型が変わる。
	r := scenario.Check(testutil.Parse(t, `{"steps": [{"id": "r", "op": "csv.read", "args": {"path": "a.csv", "header": false}, "as": "r"}], "output": "$r"}`),
		catalog(), scenario.CheckOptions{})
	if !r.OK() || r.Output.String() != "string[][]" {
		t.Fatalf("型: %v %v", r.Output, r.Err())
	}
}

// chat.send は送ったことを記録する(送ったあとでほかが失敗しても、再開で同じメッセージを二度出さない)。
func TestChatSendIsRecordedAsSent(t *testing.T) {
	svc := testutil.NewServices()
	m, j := testutil.Machine(t, testutil.Parse(t, `{"steps": [{"id": "report", "op": "chat.send", "args": {"text": "終わりました"}}]}`), catalog(), svc)
	if out := m.Run(t.Context()); out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	sent := slices.ContainsFunc(j.Events, func(e engine.Event) bool { return e.Kind == engine.EventSent && e.Step == "report" })
	if !sent || len(svc.Chat) != 1 {
		t.Fatalf("送ったことを記録しない: %v %v", j.Events, svc.Chat)
	}
}

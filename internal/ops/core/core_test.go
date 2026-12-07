package core_test

import (
	"os"
	"path/filepath"
	"reflect"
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

	bad := run(t, `{"steps": [{"id": "rows", "op": "csv.read", "args": {"path": "b.csv"}}]}`, map[string]string{"b.csv": "sku,qty\nA-1\n"})
	if bad.Status != engine.Failed || !strings.Contains(bad.Error, "列の数") {
		t.Fatalf("列の数が違う行で失敗しません: %+v", bad)
	}

	// header の有無で型が変わる。
	r := scenario.Check(testutil.Parse(t, `{"steps": [{"id": "r", "op": "csv.read", "args": {"path": "a.csv", "header": false}, "as": "r"}], "output": "$r"}`),
		catalog(), scenario.CheckOptions{})
	if !r.OK() || r.Output.String() != "string[][]" {
		t.Fatalf("型: %v %v", r.Output, r.Err())
	}
}

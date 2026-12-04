package pdf

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/pdftest"
)

// call は、data を a.pdf に置いた作業フォルダで pdf.text を呼ぶ。data が nil なら何も置かない。
func call(t *testing.T, ctx context.Context, data []byte, path string) (any, error) {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if data != nil {
		if err := root.WriteFile("a.pdf", data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Family.Specs[0].Run(ctx, &op.Call{Args: map[string]any{"path": path}, Env: &op.Env{Workdir: root}})
}

func TestText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		pages []string
		want  []any
	}{
		{"英字と画像だけのページ",
			[]string{"BT /F1 12 Tf 72 720 Td (Hello) Tj ET", "BT /F1 12 Tf 72 720 Td (World) Tj ET", ""},
			[]any{"Hello", "World", ""}},
		{"行は改行で区切る",
			[]string{"BT /F1 12 Tf 72 720 Td (first) Tj 0 -20 Td (second) Tj ET"},
			[]any{"first\nsecond"}},
		{"埋め込みなしの日本語フォント",
			[]string{"BT /F2 12 Tf 72 720 Td " + pdftest.Hex("請求書 合計金額：12,345円") + " Tj 0 -20 Td " + pdftest.Hex("株式会社サンプル 御中") + " Tj ET"},
			[]any{"請求書 合計金額：12,345円\n株式会社サンプル 御中"}},
		{"ToUnicode で読む日本語フォント",
			[]string{"BT /F3 12 Tf 72 720 Td <000100020003> Tj ET"},
			[]any{"日本語"}},
		{"ひとつの行にフォントが混ざる",
			[]string{"BT /F1 12 Tf 72 720 Td (No.1 ) Tj /F2 12 Tf " + pdftest.Hex("東京都") + " Tj ET"},
			[]any{"No.1 東京都"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := call(t, context.Background(), pdftest.Build(tt.pages...), "a.pdf")
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestTextFails(t *testing.T) {
	t.Parallel()
	valid := pdftest.Build("BT /F1 12 Tf 72 720 Td (x) Tj ET")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		name string
		ctx  context.Context
		data []byte
		path string
	}{
		{"PDF ではない", context.Background(), []byte("not a pdf"), "a.pdf"},
		{"途中で切れた PDF", context.Background(), valid[:20], "a.pdf"},
		{"ファイルがない", context.Background(), nil, "a.pdf"},
		{"作業フォルダの外", context.Background(), nil, filepath.Join("..", "a.pdf")},
		{"中断済み", canceled, valid, "a.pdf"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got, err := call(t, tt.ctx, tt.data, tt.path); err == nil {
				t.Errorf("got %q, want error", got)
			}
		})
	}
}

// 同時に読んでも、それぞれの PDF の文字が混ざらない。
func TestTextConcurrent(t *testing.T) {
	t.Parallel()
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			want := fmt.Sprintf("doc%d", i)
			data := pdftest.Build(fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", want))
			got, err := extract(context.Background(), bytes.NewReader(data), int64(len(data)))
			if err != nil || !reflect.DeepEqual(got, []any{want}) {
				t.Errorf("got %q, %v; want %q", got, err, want)
			}
		})
	}
	wg.Wait()
}

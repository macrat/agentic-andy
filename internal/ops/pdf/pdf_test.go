package pdf

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"github.com/macrat/agentic-andy/internal/op"
)

const helvetica = "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"

// heisei はフォントを埋め込まない日本語フォント。文字は UTF-16BE で書き、定義済みの CMap で読む。
const heisei = "<< /Type /Font /Subtype /Type0 /BaseFont /HeiseiMin-W3 /Encoding /UniJIS-UCS2-H " +
	"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType0 /BaseFont /HeiseiMin-W3 " +
	"/CIDSystemInfo << /Registry (Adobe) /Ordering (Japan1) /Supplement 2 >> >>] >>"

// identity は、フォントを部分的に埋め込んだ PDF と同じく、文字の番号(CID)が文字コードと無関係なフォント。
// 文字は ToUnicode の CMap だけを手がかりに読む。
const identity = "<< /Type /Font /Subtype /Type0 /BaseFont /Subset /Encoding /Identity-H /ToUnicode 3 0 R " +
	"/DescendantFonts [<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Subset " +
	"/CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> >>] >>"

// toUnicode は identity の CID 1, 2, 3 を「日」「本」「語」に対応づける。
const toUnicode = `/CIDInit /ProcSet findresource begin 12 dict begin begincmap
/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def
/CMapName /Adobe-Identity-UCS def /CMapType 2 def
1 begincodespacerange <0000> <FFFF> endcodespacerange
3 beginbfchar <0001> <65E5> <0002> <672C> <0003> <8A9E> endbfchar
endcmap CMapName currentdict /CMap defineresource pop end end`

// utf16Hex は UniJIS-UCS2-H のフォントで s を表す 16 進文字列。
func utf16Hex(s string) string {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u>>8), byte(u))
	}
	return "<" + hex.EncodeToString(b) + ">"
}

// build は、ページごとの内容ストリームを並べた PDF を作る。F1 は Helvetica、F2 は heisei、F3 は identity。
func build(pages ...string) []byte {
	// 1 がカタログ、2 がページの一覧、3 が toUnicode。i ページ目は 4+2i で、その内容は 5+2i。
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 4+2*i)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d /Resources << /Font << /F1 %s /F2 %s /F3 %s >> >> >>",
			strings.Join(kids, " "), len(pages), helvetica, heisei, identity),
		stream(toUnicode),
	}
	for i, content := range pages {
		objs = append(objs,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents %d 0 R >>", 5+2*i),
			stream(content))
	}

	var b strings.Builder
	b.WriteString("%PDF-1.7\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return []byte(b.String())
}

func stream(data string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(data), data)
}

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
			[]string{"BT /F2 12 Tf 72 720 Td " + utf16Hex("請求書 合計金額：12,345円") + " Tj 0 -20 Td " + utf16Hex("株式会社サンプル 御中") + " Tj ET"},
			[]any{"請求書 合計金額：12,345円\n株式会社サンプル 御中"}},
		{"ToUnicode で読む日本語フォント",
			[]string{"BT /F3 12 Tf 72 720 Td <000100020003> Tj ET"},
			[]any{"日本語"}},
		{"ひとつの行にフォントが混ざる",
			[]string{"BT /F1 12 Tf 72 720 Td (No.1 ) Tj /F2 12 Tf " + utf16Hex("東京都") + " Tj ET"},
			[]any{"No.1 東京都"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := call(t, context.Background(), build(tt.pages...), "a.pdf")
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestTextFails(t *testing.T) {
	t.Parallel()
	valid := build("BT /F1 12 Tf 72 720 Td (x) Tj ET")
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
			data := build(fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", want))
			got, err := extract(context.Background(), bytes.NewReader(data), int64(len(data)))
			if err != nil || !reflect.DeepEqual(got, []any{want}) {
				t.Errorf("got %q, %v; want %q", got, err, want)
			}
		})
	}
	wg.Wait()
}

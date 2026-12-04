// Package pdftest は、テストで読ませる PDF を手で組み立てる。
package pdftest

import (
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf16"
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

// Hex は F2 のフォントで s を表す 16 進文字列。
func Hex(s string) string {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u>>8), byte(u))
	}
	return "<" + hex.EncodeToString(b) + ">"
}

// Build は、ページごとの内容ストリームを並べた PDF を作る。F1 は Helvetica、F2 は日本語フォント(文字は Hex で書く)、
// F3 は ToUnicode だけで CID 1, 2, 3 を「日」「本」「語」と読むフォント。
func Build(pages ...string) []byte {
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

// Text は、ページごとの行を日本語フォントで書いた PDF を作る。
func Text(pages ...[]string) []byte {
	contents := make([]string, len(pages))
	for i, lines := range pages {
		var b strings.Builder
		b.WriteString("BT /F2 12 Tf 72 760 Td")
		for j, line := range lines {
			if j > 0 {
				b.WriteString(" 0 -20 Td")
			}
			b.WriteString(" " + Hex(line) + " Tj")
		}
		b.WriteString(" ET")
		contents[i] = b.String()
	}
	return Build(contents...)
}

func stream(data string) string {
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(data), data)
}

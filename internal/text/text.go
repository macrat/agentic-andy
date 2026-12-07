// Package text は文字列の小さな道具。
package text

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// Truncate は s を、文字の途中で切らずに n バイトまでにし、切ったことを書き足す。
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "\n…(長いので省略しました)"
}

// Numbered は、同じ名前が n 個目のときの名前。2 個目からは「名前 (2).pdf」のように番号を付ける。
func Numbered(name string, n int) string {
	if n <= 1 {
		return name
	}
	base, ext := splitExt(name)
	return fmt.Sprintf("%s (%d)%s", base, n, ext)
}

// splitExt は番号を挟む位置で名前を分ける。「.env」は全体を名前とみなし、「a.tar.gz」は「.tar.gz」を拡張子とみなす。
func splitExt(name string) (base, ext string) {
	ext = path.Ext(name)
	base = strings.TrimSuffix(name, ext)
	if inner := path.Ext(base); strings.EqualFold(inner, ".tar") && path.Base(base) != inner {
		base, ext = strings.TrimSuffix(base, inner), inner+ext
	}
	if base == "" || strings.HasSuffix(base, "/") {
		return name, ""
	}
	return base, ext
}

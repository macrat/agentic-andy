// Package text は文字列の小さな道具。
package text

import "unicode/utf8"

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

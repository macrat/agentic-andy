//go:build !linux

package browser

// utf8Locale は、Linux 以外では何も足さない。パスの文字の扱いがロケールで変わらない。
func utf8Locale() string { return "" }

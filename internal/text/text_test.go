package text

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateKeepsCharacters(t *testing.T) {
	got := Truncate(strings.Repeat("あ", 10), 4) // 「あ」は 3 バイト
	if !utf8.ValidString(got) || !strings.HasPrefix(got, "あ\n") {
		t.Fatalf("%q", got)
	}
	if got := Truncate("abc", 3); got != "abc" {
		t.Fatalf("%q", got)
	}
}

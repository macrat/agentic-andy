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

func TestSplitExt(t *testing.T) {
	for name, want := range map[string][2]string{
		"report.pdf":  {"report", ".pdf"},
		".env":        {".env", ""},
		"data.tar.gz": {"data", ".tar.gz"},
		".tar.gz":     {".tar", ".gz"},
		"README":      {"README", ""},
		"a.b.c":       {"a.b", ".c"},
	} {
		if b, e := splitExt(name); b != want[0] || e != want[1] {
			t.Errorf("%s: %q %q", name, b, e)
		}
	}
}

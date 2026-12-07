package browser

import (
	"slices"
	"testing"
)

func TestParseKeyPlus(t *testing.T) {
	for s, want := range map[string][]string{"+": nil, "Shift++": {"Shift"}, "Control+Shift++": {"Control", "Shift"}} {
		k, err := parseKey(s)
		if err != nil || k.key != '+' || !slices.Equal(k.mods, want) {
			t.Errorf("%q: %+v %v", s, k, err)
		}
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

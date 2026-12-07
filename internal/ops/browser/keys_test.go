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

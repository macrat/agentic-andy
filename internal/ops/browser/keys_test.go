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

func TestParseKeyNames(t *testing.T) {
	ctrl := controlOrMeta("ControlOrMeta")
	for s, want := range map[string]keyCombo{
		"Shift+KeyA":    {mods: []string{"Shift"}, key: 'A'},
		"Control+KeyA":  {mods: []string{"Control"}, key: 'a'},
		"KeyA":          {key: 'a'},
		"ControlOrMeta": {key: []rune(modifierKeys[ctrl].key)[0]},
	} {
		k, err := parseKey(s)
		if err != nil || k.key != want.key || !slices.Equal(k.mods, want.mods) {
			t.Errorf("%q: %+v %v", s, k, err)
		}
	}
}

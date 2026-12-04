package origin

import "testing"

func TestOf(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://Example.com/a?b": "https://example.com",
		"HTTP://a.example:8080":   "http://a.example:8080",
	} {
		if got, err := Of(raw); err != nil || got != want {
			t.Errorf("%s = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"about:blank", "file:///x", "ftp://a.example", "/relative", ""} {
		if _, err := Of(raw); err == nil {
			t.Errorf("%s: no error", raw)
		}
	}
}

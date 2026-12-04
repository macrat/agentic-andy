package origin

import "testing"

func TestOf(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://Example.com/a?b": "https://example.com",
		"HTTP://a.example:8080":   "http://a.example:8080",
		"https://a.example:443/":  "https://a.example",
		"http://a.example:80":     "http://a.example",
		"http://a.example:443":    "http://a.example:443",
		"https://日本語.JP/":         "https://xn--wgv71a119e.jp",
		"http://[::1]:80/":        "http://[::1]",
		"http://[::1]:8080/":      "http://[::1]:8080",
		"http://127.0.0.1:8080":   "http://127.0.0.1:8080",
	} {
		if got, err := Of(raw); err != nil || got != want {
			t.Errorf("%s = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"about:blank", "file:///x", "ftp://a.example", "/relative", "", "https://a b.example"} {
		if _, err := Of(raw); err == nil {
			t.Errorf("%s: no error", raw)
		}
	}
}

package llm

import (
	"errors"
	"testing"
)

// エラーの中の API キーは隠す。ローカルの LLM のダミーのキー(ふつうの言葉)は隠さない。
func TestHideKey(t *testing.T) {
	for _, c := range []struct{ key, msg, want string }{
		{"sk-1234567890abcdef", "401: invalid key sk-1234567890abcdef", "401: invalid key (API キー)"},
		{"ollama", `model "llama3" not found, try pulling it first (ollama pull llama3)`, `model "llama3" not found, try pulling it first (ollama pull llama3)`},
	} {
		if got := (hideKey{key: c.key}).hide(errors.New(c.msg)).Error(); got != c.want {
			t.Errorf("%q: %q", c.key, got)
		}
	}
}

// Package diag は、利用者や LLM に返す誤りを、送られた JSON の中の位置付きで表す。
package diag

import (
	"errors"
	"fmt"
	"strings"
)

// Error は JSON 文書の中の 1 か所の誤り。Path は RFC 6901 の JSON Pointer で、位置がなければ空。
type Error struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (e Error) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// List は誤りの一覧。空でなければ error として返せる。
type List []Error

func (l List) Error() string {
	messages := make([]string, len(l))
	for i, e := range l {
		messages[i] = e.Error()
	}
	return strings.Join(messages, "\n")
}

// Add は path の誤りを足す。
func (l *List) Add(path, format string, args ...any) {
	*l = append(*l, Error{Path: path, Message: fmt.Sprintf(format, args...)})
}

// Is は err が利用者の要求の誤り(List か Error)か。
func Is(err error) bool {
	var list List
	var one Error
	return errors.As(err, &list) || errors.As(err, &one)
}

// From は err を誤りの一覧にする。List や Error でなければ、位置のない 1 件にする。
func From(err error) List {
	var list List
	if errors.As(err, &list) {
		return list
	}
	var one Error
	if errors.As(err, &one) {
		return List{one}
	}
	return List{{Message: err.Error()}}
}

// Pointer は path の下の token を指す JSON Pointer を返す。
func Pointer(path string, tokens ...any) string {
	var b strings.Builder
	b.WriteString(path)
	for _, t := range tokens {
		b.WriteByte('/')
		s := fmt.Sprint(t)
		s = strings.ReplaceAll(s, "~", "~0")
		s = strings.ReplaceAll(s, "/", "~1")
		b.WriteString(s)
	}
	return b.String()
}

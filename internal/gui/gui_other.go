//go:build !windows && !darwin

package gui

import (
	"errors"
	"log/slog"
	"net/http"
)

// Run は、画面を出せない OS ではエラーを返す。
func Run(*slog.Logger, func() (http.Handler, error)) error {
	return errors.New("この OS では画面を出せません。andy serve で常駐させ、ブラウザで開いてください")
}

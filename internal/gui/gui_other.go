//go:build !windows && !darwin && !linux

package gui

import (
	"errors"
	"log/slog"
)

// App は、画面を出せない OS では作れない。
type App struct{}

// New は、画面を出せない OS ではエラーを返す。
func New(*slog.Logger) (*App, error) {
	return nil, errors.New("この OS では画面を出せません。andy serve で常駐させ、ブラウザで開いてください")
}

func (*App) Run(string, Scheduler) error { panic("unreachable") }
func (*App) Quit()                       { panic("unreachable") }
func (*App) Notify(Notice)               { panic("unreachable") }

// Notice は OS の通知。
type Notice struct{ ID, Title, Body, Path string }

// Package instance は、データフォルダの場所を決め、同じデータフォルダを開くプロセスを 1 つに限って App を開く。
// GUI と CLI のどの組み合わせでも二重に起動しない。
package instance

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/gofrs/flock"

	"github.com/macrat/agentic-andy/internal/app"
)

// DefaultDataDir は OS ごとのデータフォルダ。
func DefaultDataDir() (string, error) {
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "AgenticAndy"), nil
		}
		return "", errors.New("LOCALAPPDATA がありません")
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, "Library", "Application Support", "AgenticAndy"), nil
	default:
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".local", "share", "agentic-andy"), nil
	}
}

// ErrRunning は、同じデータフォルダを別のプロセス(GUI か CLI)が開いているときのエラー。
var ErrRunning = errors.New("Agentic Andy はすでに起動しています(GUI か CLI が同じデータフォルダを使っています)")

// Lock は同じデータフォルダを開くプロセスを 1 つに限る。返した関数でロックを外す。
func Lock(dataDir string) (func() error, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	l := flock.New(filepath.Join(dataDir, "andy.lock"))
	ok, err := l.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrRunning
	}
	return l.Unlock, nil
}

// Open はデータフォルダ(空なら OS ごとの既定の場所)をロックして App を開く。返した関数で閉じてロックを外す。
func Open(dataDir string, lg *slog.Logger) (*app.App, func() error, error) {
	if dataDir == "" {
		d, err := DefaultDataDir()
		if err != nil {
			return nil, nil, err
		}
		dataDir = d
	}
	unlock, err := Lock(dataDir)
	if err != nil {
		return nil, nil, err
	}
	a, err := app.Open(app.Options{DataDir: dataDir, Log: lg})
	if err != nil {
		return nil, nil, errors.Join(err, unlock())
	}
	return a, func() error { return errors.Join(a.Close(), unlock()) }, nil
}

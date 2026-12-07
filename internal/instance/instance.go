// Package instance は、データフォルダの場所を決め、同じデータフォルダを開くプロセスを 1 つに限って App を開く。
// GUI と CLI のどの組み合わせでも二重に起動しない。
package instance

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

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

// Instance はロックして開いたデータフォルダ。
type Instance struct {
	App    *app.App
	Dir    string // データフォルダ
	unlock func() error
}

// Open はデータフォルダ(空なら OS ごとの既定の場所)をロックして App を開く。
func Open(dataDir string, lg *slog.Logger) (*Instance, error) {
	if dataDir == "" {
		d, err := DefaultDataDir()
		if err != nil {
			return nil, err
		}
		dataDir = d
	}
	unlock, err := Lock(dataDir)
	if err != nil {
		return nil, err
	}
	a, err := app.Open(app.Options{DataDir: dataDir, Log: lg})
	if err != nil {
		return nil, errors.Join(err, unlock())
	}
	return &Instance{App: a, Dir: dataDir, unlock: unlock}, nil
}

// Close は App を閉じてロックを外す。
func (i *Instance) Close() error { return errors.Join(i.App.Close(), i.unlock()) }

// Unlock はロックを外す。App.Close で閉じたあと、データフォルダに書き終えてから呼ぶ。
func (i *Instance) Unlock() error { return i.unlock() }

// exitErrorFile は、画面を出したあとで知らせられなかった終了のときのエラーを、次に起動したときに知らせるために残すファイル。
// andy.db を閉じられなかったときのものなので、andy.db には書かない。
const exitErrorFile = "exit-errors.txt"

// RecordExitError は、終了のときに知らせられなかったエラーを、次に起動したときに AlertExitErrors で知らせるために残す。
func (i *Instance) RecordExitError(err error) error { return recordExitError(i.Dir, err) }

// AlertExitErrors は、前に終了したときに残したエラーを App.Alert で知らせ、利用者が知らせを閉じたら消す
// (閉じる前に終わったら、次に起動したときにもう一度知らせる)。起動できたあとに呼ぶ。
func (i *Instance) AlertExitErrors() {
	path := filepath.Join(i.Dir, exitErrorFile)
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return
	case err != nil:
		i.App.Alert("前回の終了のときのエラーを読めません", err)
		return
	}
	prev := strings.TrimSpace(string(b))
	if prev == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			i.App.Alert("前回の終了のときのエラーの記録を消せません", err)
		}
		return
	}
	const msg = "前回の終了のときにエラーが起きました"
	text := msg + ": " + prev
	// 知らせが変わるたびに、この知らせが閉じられたかを確かめる。知らせを閉じている途中に知らせを足さないよう、
	// 記録は別の goroutine で消す。
	changed := make(chan struct{}, 1)
	unsubscribe := i.App.Subscribe(func(topic string, data any) {
		if topic == app.TopicAlerts {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	})
	i.App.Alert(msg, errors.New(prev))
	go func() {
		defer unsubscribe()
		for slices.Contains(i.App.Alerts(), text) {
			select {
			case <-changed:
			case <-i.App.Done():
				if slices.Contains(i.App.Alerts(), text) {
					return // 閉じる前に終わったので、次の起動でもう一度知らせる
				}
			}
		}
		if err := forgetExitErrors(path, b); err != nil {
			i.App.Alert("前回の終了のときのエラーの記録を消せません(次の起動でもう一度知らせます)", err)
		}
	}()
}

// exitErrorMu は、終了のときのエラーを残すことと、知らせたエラーを消すことを順に行う。
var exitErrorMu sync.Mutex

// forgetExitErrors は、知らせた記録 shown を消す。知らせたあとに残したエラーは、次の起動で知らせるために残す。
func forgetExitErrors(path string, shown []byte) error {
	exitErrorMu.Lock()
	defer exitErrorMu.Unlock()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	rest, ok := bytes.CutPrefix(b, shown)
	if !ok {
		return nil // 知らせたものとは別の記録になっている
	}
	if len(rest) == 0 {
		return os.Remove(path)
	}
	return os.WriteFile(path, rest, 0o600)
}

func recordExitError(dataDir string, err error) error {
	exitErrorMu.Lock()
	defer exitErrorMu.Unlock()
	f, ferr := os.OpenFile(filepath.Join(dataDir, exitErrorFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return ferr
	}
	_, werr := fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.DateTime), err)
	return errors.Join(werr, f.Close())
}

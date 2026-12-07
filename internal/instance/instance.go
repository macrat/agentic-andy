// Package instance は、データフォルダの場所を決め、同じデータフォルダを開くプロセスを 1 つに限って App を開く。
// GUI と CLI のどの組み合わせでも二重に起動しない。
package instance

import (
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
	wg     sync.WaitGroup // データフォルダに書く goroutine。ロックを外す前に待つ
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
func (i *Instance) Close() error {
	err := i.App.Close()
	return errors.Join(err, i.Unlock())
}

// Unlock はロックを外す。App.Close で閉じたあと、データフォルダに書き終えてから呼ぶ。
func (i *Instance) Unlock() error {
	i.wg.Wait()
	return i.unlock()
}

// exitErrorFile は、画面を出したあとで知らせられなかった終了のときのエラーを、次に起動したときに知らせるために残すファイル。
// andy.db を閉じられなかったときのものなので、andy.db には書かない。知らせるときに exitErrorShownFile へ移し、
// 利用者が知らせを閉じたら消す(知らせている間に残したエラーは、exitErrorFile に残って次の起動で知らせる)。
const (
	exitErrorFile      = "exit-errors.txt"
	exitErrorShownFile = "exit-errors-shown.txt"
)

// RecordExitError は、終了のときに知らせられなかったエラーを、次に起動したときに AlertExitErrors で知らせるために残す。
func (i *Instance) RecordExitError(err error) error { return recordExitError(i.Dir, err) }

// AlertExitErrors は、前に終了したときに残したエラーを App.Alert で知らせ、利用者が知らせを閉じたら消す
// (閉じる前に終わったら、次に起動したときにもう一度知らせる)。起動できたあとに呼ぶ。
func (i *Instance) AlertExitErrors() {
	shown := filepath.Join(i.Dir, exitErrorShownFile)
	b, err := takeExitErrors(filepath.Join(i.Dir, exitErrorFile), shown)
	if err != nil {
		i.App.Alert("前回の終了のときのエラーを読めません", err)
		return
	}
	prev := strings.TrimSpace(string(b))
	if prev == "" {
		if err := os.Remove(shown); err != nil && !errors.Is(err, fs.ErrNotExist) {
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
	i.wg.Go(func() {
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
		if err := os.Remove(shown); err != nil && !errors.Is(err, fs.ErrNotExist) {
			i.App.Alert("前回の終了のときのエラーの記録を消せません(次の起動でもう一度知らせます)", err)
		}
	})
}

// takeExitErrors は、残したエラー records を知らせるもの shown の後ろに移し、知らせるものを返す。
// 移す途中で止まっても失わないよう、足してから消す。
func takeExitErrors(records, shown string) ([]byte, error) {
	b, err := os.ReadFile(records)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		f, err := os.OpenFile(shown, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_, werr := f.Write(b)
		if err := errors.Join(werr, f.Close()); err != nil {
			return nil, err
		}
		if err := os.Remove(records); err != nil {
			return nil, err
		}
	}
	b, err = os.ReadFile(shown)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func recordExitError(dataDir string, err error) error {
	f, ferr := os.OpenFile(filepath.Join(dataDir, exitErrorFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return ferr
	}
	_, werr := fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.DateTime), err)
	return errors.Join(werr, f.Close())
}

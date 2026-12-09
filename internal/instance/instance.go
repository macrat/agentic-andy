// Package instance は、データフォルダの場所を決め、同じデータフォルダを開くプロセスを 1 つに限って App を開く。
// GUI と CLI のどの組み合わせでも二重に起動しない。
package instance

import (
	"crypto/rand"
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
	// データフォルダに書く goroutine。ロックを外すときに止めて(stop)、終わるのを待つ。
	wg         sync.WaitGroup
	stop       chan struct{}
	stopOnce   sync.Once
	alertsOnce sync.Once
	exitAlert  string // AlertExitErrors が出した知らせ(閉じるまで残したファイルにあり、閉じなければ次の起動でもう一度知らせる)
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
	return &Instance{App: a, Dir: dataDir, unlock: unlock, stop: make(chan struct{})}, nil
}

// Close は App を閉じて(CloseApp)ロックを外す。
func (i *Instance) Close() error {
	err := i.CloseApp()
	return errors.Join(err, i.Unlock())
}

// CloseApp は App を閉じ、利用者がまだ閉じていない知らせ(App.Alerts)を、次の起動で知らせるよう残す。
func (i *Instance) CloseApp() error {
	err := i.App.Close()
	i.stopWriting()
	var kept error
	for _, t := range i.App.Alerts() {
		if t != i.exitAlert {
			kept = errors.Join(kept, i.RecordExitError(errors.New(t)))
		}
	}
	if kept != nil {
		err = errors.Join(err, fmt.Errorf("閉じていない知らせを、次の起動で知らせるように残せません: %w", kept))
	}
	return err
}

// Unlock はロックを外す。CloseApp で閉じたあと、データフォルダに書き終えてから呼ぶ。
func (i *Instance) Unlock() error {
	i.stopWriting()
	return i.unlock()
}

// stopWriting は、データフォルダに書く goroutine を止めて、終わるのを待つ。
func (i *Instance) stopWriting() {
	i.stopOnce.Do(func() { close(i.stop) })
	i.wg.Wait()
}

// exitErrorFile は、画面を出したあとで知らせられなかった終了のときのエラーを、次に起動したときに知らせるために残すファイル。
// andy.db を閉じられなかったときのものなので、andy.db には書かない。知らせるときに exitErrorShownFile へ移し、
// 利用者が知らせを閉じたら消す(知らせている間に残したエラーは、exitErrorFile に残って次の起動で知らせる)。
// exitPendingPattern は、閉じ終わらないうちに終わるかもしれないときに仮に残すエラー(起動ごとに別のファイル)。
// 閉じ終えたら消し、残っていれば(閉じ終わらないうちに終わったので)次の起動で exitErrorFile に移して知らせる。
const (
	exitErrorFile      = "exit-errors.txt"
	exitErrorShownFile = "exit-errors-shown.txt"
	exitPendingPattern = "exit-pending-*.txt"
)

// RecordExitError は、終了のときに知らせられなかったエラーを、次に起動したときに AlertExitErrors で知らせるために残す。
func (i *Instance) RecordExitError(err error) error {
	return appendLine(filepath.Join(i.Dir, exitErrorFile), err)
}

// RecordPendingExitError は、閉じ終わらないうちに終わるかもしれないことを仮に残す。返す関数で消す。
func (i *Instance) RecordPendingExitError(err error) (clear func() error, rerr error) {
	path := filepath.Join(i.Dir, strings.Replace(exitPendingPattern, "*", rand.Text(), 1))
	clear = func() error {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := appendLine(path, err); err != nil {
		// 書きかけのものを残すと、閉じ終えても次の起動で閉じ終わらなかったと知らせてしまう。
		return nil, errors.Join(err, clear())
	}
	return clear, nil
}

// AlertExitErrors は、前に終了したときに残したエラーを App.Alert で知らせ、利用者が知らせを閉じたら消す
// (閉じる前に終わったら、次に起動したときにもう一度知らせる)。起動できたあとに呼ぶ。2 度目からは何もしない。
func (i *Instance) AlertExitErrors() { i.alertsOnce.Do(i.alertExitErrors) }

func (i *Instance) alertExitErrors() {
	shown, records := filepath.Join(i.Dir, exitErrorShownFile), filepath.Join(i.Dir, exitErrorFile)
	// 前回までに、閉じ終わらないうちに終わったなら、仮に残したものも知らせる。
	entries, perr := os.ReadDir(i.Dir)
	for _, e := range entries {
		if ok, _ := filepath.Match(exitPendingPattern, e.Name()); ok {
			perr = errors.Join(perr, appendFile(filepath.Join(i.Dir, e.Name()), records))
		}
	}
	b, moved, err := takeExitErrors(records, shown)
	err = errors.Join(perr, err)
	if err != nil {
		// 移せなくても、読めたものは知らせる。
		i.App.Alert("前回の終了のときのエラーの記録を整理できません(閉じても、次の起動で同じエラーをもう一度知らせることがあります)", err)
	}
	// 知らせたものを閉じたら消す。移せなかったものは、次の起動でもう一度移して知らせる。
	forget := func() error {
		if !moved {
			return nil
		}
		if err := os.Remove(shown); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	prev := strings.TrimSpace(string(b))
	if prev == "" {
		if err := forget(); err != nil {
			i.App.Alert("前回の終了のときのエラーの記録を消せません", err)
		}
		return
	}
	const msg = "前回の終了のときにエラーが起きました"
	text := msg + ": " + prev
	i.exitAlert = text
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
			case <-i.stop:
				if slices.Contains(i.App.Alerts(), text) {
					return // 閉じる前に終わったので、次の起動でもう一度知らせる
				}
			}
		}
		if err := forget(); err != nil {
			i.App.Alert("前回の終了のときのエラーの記録を消せません(次の起動でもう一度知らせます)", err)
		}
	})
}

// takeExitErrors は、残したエラー records を知らせるもの shown の後ろに移し、知らせるものを返す。
// moved は、知らせるものがすべて shown にあるか(知らせたあとで shown を消してよいか)。
// 移せなくても、読めたものは返す。移す途中で止まっても失わないよう、shown を書き換えてから records を消す。
func takeExitErrors(records, shown string) (b []byte, moved bool, err error) {
	old, err := readIfExists(shown)
	if err != nil {
		rec, rerr := readIfExists(records)
		return rec, false, errors.Join(err, rerr)
	}
	rec, err := readIfExists(records)
	if err != nil || len(rec) == 0 {
		return old, true, err
	}
	all := append(old, rec...)
	if err := replaceFile(shown, all); err != nil {
		return all, false, err
	}
	if err := os.Remove(records); err != nil {
		// 消せなければ、知らせるものを戻す(次の起動で同じものをもう一度移す。知らせるものに重ねない)。
		return all, false, errors.Join(err, replaceFile(shown, old))
	}
	return all, true, nil
}

// appendFile は from を to の後ろに足してから消す(止まっても失わないよう、足してから消す)。
func appendFile(from, to string) error {
	b, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Remove(from); err != nil {
		// 消せなければ空にして、次に同じものを足さない。
		return errors.Join(err, os.Truncate(from, 0))
	}
	return nil
}

func readIfExists(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// replaceFile は path の中身を b に置き換える。途中で止まっても前の中身か b のどちらかが残るよう、別のファイルに書いてから名前を変える。
// 書いた中身はディスクに書き出してから名前を変える(名前の変更だけが先に残らないよう)。
func replaceFile(path string, b []byte) error {
	tmp := path + ".tmp"
	err := writeSynced(tmp, b)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		if rerr := os.Remove(tmp); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	return err
}

func writeSynced(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// appendLine は、エラーを時刻を付けて 1 行で path の後ろに足す。
func appendLine(path string, err error) error {
	f, ferr := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if ferr != nil {
		return ferr
	}
	_, werr := fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.DateTime), err)
	return errors.Join(werr, f.Close())
}

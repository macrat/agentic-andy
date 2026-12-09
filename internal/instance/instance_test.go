package instance

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLock(t *testing.T) {
	dir := t.TempDir()
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); err != ErrRunning {
		t.Fatalf("二重に開ける: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	u2, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := u2(); err != nil {
		t.Fatal(err)
	}
}

// 終了のときに知らせられなかったエラーは、次に起動したときに一度だけ知らせる。
func TestExitErrors(t *testing.T) {
	inst, err := Open(t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := inst.Close(); err != nil {
			t.Error(err)
		}
	})
	records, shown := filepath.Join(inst.Dir, exitErrorFile), filepath.Join(inst.Dir, exitErrorShownFile)
	gone := func(path, why string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return
			} else if time.Now().After(deadline) {
				t.Fatal(why, err)
			}
		}
	}
	for _, e := range []error{errors.New("一つめ"), errors.New("二つめ")} {
		if err := inst.RecordExitError(e); err != nil {
			t.Fatal(err)
		}
	}
	inst.AlertExitErrors()
	got := inst.App.Alerts()
	if len(got) != 1 || !strings.Contains(got[0], "一つめ") || !strings.Contains(got[0], "二つめ") {
		t.Fatalf("%q", got)
	}
	// 利用者が閉じるまでは残す(見る前に終わったら、次の起動でもう一度知らせる)。
	if _, err := os.Stat(shown); err != nil {
		t.Fatal("閉じる前に記録を消した", err)
	}
	// 知らせている間に残したエラーは、閉じても消さずに次の起動で知らせる。
	if err := inst.RecordExitError(errors.New("三つめ")); err != nil {
		t.Fatal(err)
	}
	inst.App.DismissAlerts(inst.App.Alerts())
	gone(shown, "閉じたのに記録が残っている")
	if b, err := os.ReadFile(records); err != nil || !strings.Contains(string(b), "三つめ") || strings.Contains(string(b), "一つめ") {
		t.Fatalf("知らせている間に残したエラー: %q %v", b, err)
	}

	inst.AlertExitErrors() // 知らせるのは起動したときの 1 度だけ
	if got := inst.App.Alerts(); len(got) != 0 {
		t.Fatalf("二度知らせた: %q", got)
	}
}

// 知らせを閉じる前に終わったら、次の起動でもう一度、そのあとに残したエラーと一緒に知らせる。
func TestExitErrorsShownAgainUntilDismissed(t *testing.T) {
	dir := t.TempDir()
	inst, err := Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			inst.Close()
		}
	})
	if err := inst.RecordExitError(errors.New("一つめ")); err != nil {
		t.Fatal(err)
	}
	inst.AlertExitErrors()
	inst.App.Alert("監視フォルダを読めません", errors.New("permission denied")) // 閉じないまま終わる知らせも、次の起動で知らせる
	closed = true
	if err := errors.Join(inst.CloseApp(), inst.RecordExitError(errors.New("二つめ")), inst.Unlock()); err != nil {
		t.Fatal(err)
	}
	next, err := Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { next.Close() })
	inst = next
	inst.AlertExitErrors()
	if got := inst.App.Alerts(); len(got) != 1 || strings.Count(got[0], "一つめ") != 1 || !strings.Contains(got[0], "二つめ") ||
		!strings.Contains(got[0], "監視フォルダを読めません: permission denied") {
		t.Fatalf("%q", got)
	}
}

func TestNoExitErrors(t *testing.T) {
	inst, err := Open(t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Close() })
	inst.AlertExitErrors()
	if got := inst.App.Alerts(); len(got) != 0 {
		t.Fatalf("残していないのに知らせた: %q", got)
	}
}

// 知らせるものへ移せなくても、残したエラーは知らせ、閉じても消さない。
func TestExitErrorsThatCannotBeMoved(t *testing.T) {
	inst, err := Open(t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			inst.Close()
		}
	})
	shown := filepath.Join(inst.Dir, exitErrorShownFile)
	if err := os.Mkdir(shown, 0o700); err != nil { // 読めない
		t.Fatal(err)
	}
	if err := inst.RecordExitError(errors.New("一つめ")); err != nil {
		t.Fatal(err)
	}
	inst.AlertExitErrors()
	got := inst.App.Alerts()
	if len(got) != 2 || !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "一つめ") }) {
		t.Fatalf("%q", got)
	}
	inst.App.DismissAlerts(inst.App.Alerts())
	closed = true
	if err := inst.Close(); err != nil { // 消す goroutine を終わらせる
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(inst.Dir, exitErrorFile)); err != nil || !strings.Contains(string(b), "一つめ") {
		t.Fatalf("移せなかった記録を消した: %q %v", b, err)
	}
	if _, err := os.Stat(shown); err != nil {
		t.Fatal("読めなかった知らせるものを消した", err)
	}
}

// 閉じ終わらないうちに終わったときに仮に残したものは、次の起動で知らせる。閉じ終えて消したものは知らせない。
func TestPendingExitErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Andy [work]") // パターンの文字を含むフォルダでも見つける
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	inst, err := Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	clear, err := inst.RecordPendingExitError(errors.New("消すもの"))
	if err != nil || clear() != nil {
		t.Fatal(err)
	}
	if _, err := inst.RecordPendingExitError(errors.New("閉じ終わらない")); err != nil {
		t.Fatal(err)
	}
	if err := inst.Close(); err != nil {
		t.Fatal(err)
	}
	inst, err = Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inst.Close() })
	inst.AlertExitErrors()
	got := inst.App.Alerts()
	if len(got) != 1 || !strings.Contains(got[0], "閉じ終わらない") || strings.Contains(got[0], "消すもの") {
		t.Fatalf("%q", got)
	}
}

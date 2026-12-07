package instance

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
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
	inst.AlertExitErrors()
	if got := inst.App.Alerts(); len(got) != 0 {
		t.Fatalf("残していないのに知らせた: %q", got)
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
	path := filepath.Join(inst.Dir, exitErrorFile)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("閉じる前に記録を消した", err)
	}
	inst.App.DismissAlerts()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("閉じたのに記録が残っている", err)
		}
	}
	inst.AlertExitErrors()
	if got := inst.App.Alerts(); len(got) != 0 {
		t.Fatalf("二度知らせた: %q", got)
	}

	// 同じ知らせがすでに出ていても、閉じたら記録を消す。
	if err := inst.RecordExitError(errors.New("三つめ")); err != nil {
		t.Fatal(err)
	}
	inst.AlertExitErrors()
	inst.AlertExitErrors()
	// 知らせたあとに残したエラーは、閉じても消さずに次の起動で知らせる。
	if err := inst.RecordExitError(errors.New("四つめ")); err != nil {
		t.Fatal(err)
	}
	inst.App.DismissAlerts()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("知らせたあとに残したエラーまで消した", err)
		}
		if !strings.Contains(string(b), "三つめ") {
			if !strings.Contains(string(b), "四つめ") {
				t.Fatalf("%q", b)
			}
			break
		} else if time.Now().After(deadline) {
			t.Fatal("同じ知らせが出ていたときに、閉じても記録が残っている")
		}
	}
}

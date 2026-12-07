package instance

import (
	"errors"
	"strings"
	"testing"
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

// 終了のときに知らせられなかったエラーは、次に起動したときに一度だけ読める。
func TestExitErrors(t *testing.T) {
	dir := t.TempDir()
	if got, err := TakeExitErrors(dir); got != "" || err != nil {
		t.Fatalf("残していないのに読めた: %q %v", got, err)
	}
	for _, e := range []error{errors.New("一つめ"), errors.New("二つめ")} {
		if err := RecordExitError(dir, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := TakeExitErrors(dir)
	if err != nil || !strings.Contains(got, "一つめ") || !strings.Contains(got, "二つめ") {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := TakeExitErrors(dir); got != "" {
		t.Fatalf("二度読めた: %q", got)
	}
}

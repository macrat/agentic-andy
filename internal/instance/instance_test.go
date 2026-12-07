package instance

import "testing"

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

package cli

import (
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// 表示を止め、行の編集と Ctrl+C のシグナルは端末に任せる。戻せば元の設定になる。
func TestNoEcho(t *testing.T) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer m.Close()
	if err := unix.IoctlSetPointerInt(int(m.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skip(err)
	}
	n, err := unix.IoctlGetInt(int(m.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skip(err)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer s.Close()
	fd := int(s.Fd())
	restore, err := noEcho(fd)
	if err != nil {
		t.Fatal(err)
	}
	restored := false
	defer func() {
		if !restored {
			restore()
		}
	}()
	tm, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		t.Fatal(err)
	}
	if tm.Lflag&unix.ECHO != 0 || tm.Lflag&unix.ICANON == 0 || tm.Lflag&unix.ISIG == 0 {
		t.Fatalf("%b", tm.Lflag)
	}
	if tm.Cc[unix.VQUIT] != vdisable || tm.Cc[unix.VSUSP] != vdisable || tm.Cc[unix.VINTR] == vdisable {
		t.Fatalf("Ctrl+\\ と Ctrl+Z だけをシグナルにしない: %v", tm.Cc)
	}
	restore()
	restored = true
	if tm, err := unix.IoctlGetTermios(fd, ioctlGetTermios); err != nil || tm.Lflag&unix.ECHO == 0 || tm.Cc[unix.VSUSP] == vdisable {
		t.Fatal("表示する設定に戻りません", err)
	}
}

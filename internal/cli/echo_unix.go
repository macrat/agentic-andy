//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package cli

import (
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
)

// noEcho は端末の入力を表示しないようにし、元に戻す関数を返す。行の編集(Backspace や Ctrl+U)と
// Ctrl+C のシグナルは端末に任せたままにする。表示を止めている間は Ctrl+\ と Ctrl+Z を受けて捨てる
// (表示を止めたまま終わったり、止まっている間に端末の設定を戻されたりしないため)。
func noEcho(fd int) (restore func(), err error) {
	t, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	old := *t
	t.Lflag &^= unix.ECHO
	t.Lflag |= unix.ICANON | unix.ISIG
	held := make(chan os.Signal, 1)
	signal.Notify(held, syscall.SIGQUIT, syscall.SIGTSTP)
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, t); err != nil {
		signal.Stop(held)
		return nil, err
	}
	return func() {
		unix.IoctlSetTermios(fd, ioctlSetTermios, &old)
		signal.Stop(held) // ふだんの扱いに戻す
	}, nil
}

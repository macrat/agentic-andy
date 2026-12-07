//go:build linux || darwin

package cli

import "golang.org/x/sys/unix"

// noEcho は端末の入力を表示しないようにし、元に戻す関数を返す。行の編集(Backspace や Ctrl+U)と
// Ctrl+C のシグナルは端末に任せたままにする。
func noEcho(fd int) (restore func(), err error) {
	t, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return nil, err
	}
	old := *t
	t.Lflag &^= unix.ECHO
	t.Lflag |= unix.ICANON | unix.ISIG
	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, t); err != nil {
		return nil, err
	}
	return func() { unix.IoctlSetTermios(fd, ioctlSetTermios, &old) }, nil
}

//go:build darwin || freebsd || netbsd || openbsd

package cli

import "golang.org/x/sys/unix"

const ioctlGetTermios, ioctlSetTermios = unix.TIOCGETA, unix.TIOCSETA

const vdisable = 0xff // 制御文字を割り当てない(_POSIX_VDISABLE)

// stopChars は、キーボードから止める・終わらせるシグナルを送る制御文字(Ctrl+C を除く)。
var stopChars = []int{unix.VQUIT, unix.VSUSP, unix.VDSUSP}

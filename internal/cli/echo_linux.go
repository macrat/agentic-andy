package cli

import "golang.org/x/sys/unix"

const ioctlGetTermios, ioctlSetTermios = unix.TCGETS, unix.TCSETS

const vdisable = 0 // 制御文字を割り当てない(_POSIX_VDISABLE)

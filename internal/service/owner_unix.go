//go:build unix

package service

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByMe は、フォルダが自分のもので、ほかの人が書き込めないか。
func ownedByMe(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm()&0o022 == 0
}

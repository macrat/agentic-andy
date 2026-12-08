//go:build unix

package store

import (
	"os"
	"syscall"
)

// ownedByOther は、ファイルがほかの利用者のものか(権限を変えられないのはファイルシステムのせいではない)。
func ownedByOther(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) != os.Getuid()
}

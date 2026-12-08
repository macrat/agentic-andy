//go:build !unix

package store

import "os"

// ownedByOther は、ファイルがほかの利用者のものか。持ち主を調べられない OS では偽。
func ownedByOther(os.FileInfo) bool { return false }

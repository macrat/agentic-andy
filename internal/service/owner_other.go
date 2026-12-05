//go:build !unix

package service

import "io/fs"

// ownedByMe は常に真。Windows の一時ファイルのフォルダは利用者ごとにある。
func ownedByMe(fs.FileInfo) bool { return true }

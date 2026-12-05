package main

import (
	"os"
	"syscall"
)

// attachConsole は、画面のアプリとしてビルドした exe を CLI で使うときに、起動したコンソールに入出力をつなぐ。
// パイプやファイルにつないで起動したものは、そのまま使う。
func attachConsole() {
	const attachParentProcess = ^uintptr(0) // ATTACH_PARENT_PROCESS
	attach := syscall.NewLazyDLL("kernel32.dll").NewProc("AttachConsole")
	if r, _, _ := attach.Call(attachParentProcess); r == 0 {
		return
	}
	reopen := func(f **os.File, name string) {
		if *f != nil && (*f).Fd() != 0 && (*f).Fd() != uintptr(syscall.InvalidHandle) {
			return
		}
		if c, err := os.OpenFile(name, os.O_RDWR, 0); err == nil {
			*f = c
		}
	}
	reopen(&os.Stdin, "CONIN$")
	reopen(&os.Stdout, "CONOUT$")
	reopen(&os.Stderr, "CONOUT$")
}

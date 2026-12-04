package main

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// hasConsole は、エラーの出し先があるか。
var hasConsole = attachConsole()

// 画面のアプリとしてビルドする(-H windowsgui)ので、コンソールから起動しても標準出力がつながっていない。
// 起動したコンソールがあれば、つながっていない出力をそこにつなぐ。
func attachConsole() bool {
	if valid(windows.STD_ERROR_HANDLE) && valid(windows.STD_OUTPUT_HANDLE) {
		return true
	}
	const attachParentProcess = ^uintptr(0)
	if r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole").Call(attachParentProcess); r == 0 {
		return valid(windows.STD_ERROR_HANDLE)
	}
	for _, f := range []**os.File{&os.Stdout, &os.Stderr} {
		if (*f).Fd() == 0 || windows.Handle((*f).Fd()) == windows.InvalidHandle {
			if c, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
				*f = c
			}
		}
	}
	return true
}

func valid(std uint32) bool {
	h, err := windows.GetStdHandle(std)
	return err == nil && h != 0 && h != windows.InvalidHandle
}

// reportError は、コンソールがなければ(エクスプローラーから起動したとき)メッセージボックスで知らせる。
func reportError(msg string) {
	if hasConsole {
		fmt.Fprintln(os.Stderr, msg)
		return
	}
	text, _ := windows.UTF16PtrFromString(msg)
	title, _ := windows.UTF16PtrFromString("Agentic Andy")
	windows.MessageBox(0, text, title, windows.MB_OK|windows.MB_ICONERROR)
}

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
	out, errOut := valid(windows.STD_OUTPUT_HANDLE), valid(windows.STD_ERROR_HANDLE)
	if out && errOut {
		return true
	}
	const attachParentProcess = ^uintptr(0)
	if r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole").Call(attachParentProcess); r == 0 {
		return errOut
	}
	if !out {
		os.Stdout = openConsole(os.Stdout)
	}
	if !errOut {
		os.Stderr = openConsole(os.Stderr)
	}
	return true
}

func valid(std uint32) bool {
	h, err := windows.GetStdHandle(std)
	return err == nil && h != 0 && h != windows.InvalidHandle
}

func openConsole(fallback *os.File) *os.File {
	f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
	if err != nil {
		return fallback
	}
	return f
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

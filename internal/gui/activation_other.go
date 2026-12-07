//go:build !windows

package gui

// relaunchWith は、Windows 以外では何もしない(OS の通知を押しても、アプリを起動し直さない)。
func relaunchWith(string, []string) error { return nil }

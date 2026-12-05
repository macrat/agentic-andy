//go:build !linux

package gui

// trayAvailable は、Windows のシステムトレイと macOS のメニューバーでは常に真。
func trayAvailable() bool { return true }

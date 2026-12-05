//go:build windows || darwin

package gui

// trayShown は、トレイのアイコンが出ているかどうか。Windows と macOS では OS がいつも出す。
func trayShown() bool { return true }

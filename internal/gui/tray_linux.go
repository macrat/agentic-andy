package gui

import "github.com/godbus/dbus/v5"

// trayAvailable は、トレイ(StatusNotifierItem を受け取るもの)がデスクトップにあるか。
func trayAvailable() bool {
	conn, err := dbus.SessionBus()
	if err != nil {
		return false
	}
	var has bool
	err = conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.kde.StatusNotifierWatcher").Store(&has)
	return err == nil && has
}

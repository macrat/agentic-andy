package gui

import (
	"context"
	"time"

	"github.com/godbus/dbus/v5"
)

// trayShown は、トレイのアイコンが出ているかどうか。
// Linux のトレイは StatusNotifierItem で、それを映す側(KDE のパネルや GNOME の AppIndicator 拡張など)がいないデスクトップもある。
func trayShown() bool {
	conn, err := dbus.SessionBus()
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var shown bool
	err = conn.Object("org.kde.StatusNotifierWatcher", "/StatusNotifierWatcher").
		CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart,
			"org.kde.StatusNotifierWatcher", "IsStatusNotifierHostRegistered").
		Store(&shown)
	return err == nil && shown
}

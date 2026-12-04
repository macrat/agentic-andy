//go:build windows || darwin

// Package gui は、システムトレイに常駐して画面の窓を出す。窓を閉じても動き続け、トレイの「終了」で止まる。
package gui

import (
	_ "embed"
	"log/slog"
	"net/http"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed icon.png
var icon []byte

// Run はトレイと窓を出し、終了を選ぶまで戻らない。
// すでに動いていれば、そちらの窓を前に出してこのプロセスを終える。
// open はそれを確かめた後に呼ぶ。open が返す http.Handler が窓の中のページと API を出す。
func Run(log *slog.Logger, open func() (http.Handler, error)) error {
	var handler http.Handler
	var window *application.WebviewWindow
	show := func() { window.Show().Focus() }
	app := application.New(application.Options{
		Name:   "Agentic Andy",
		Logger: log,
		// 要求が来るのは app.Run の後なので、handler はその前に決まっている
		Assets: application.AssetOptions{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r)
		})},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "com.github.macrat.agentic-andy",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { show() },
		},
		Mac: application.MacOptions{ActivationPolicy: application.ActivationPolicyAccessory},
	})
	h, err := open()
	if err != nil {
		return err
	}
	handler = h

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "Agentic Andy",
		Width:  1280,
		Height: 800,
		URL:    "/",
	})
	window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		window.Hide()
		e.Cancel()
	})

	menu := app.NewMenu()
	menu.Add("開く").OnClick(func(*application.Context) { show() })
	menu.AddSeparator()
	menu.Add("終了").OnClick(func(*application.Context) { app.Quit() })
	tray := app.SystemTray.New()
	tray.SetIcon(icon)
	tray.SetTooltip("Agentic Andy")
	tray.SetMenu(menu)
	tray.OnClick(show)

	return app.Run()
}

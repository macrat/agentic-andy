//go:build windows || darwin

// Package gui は、システムトレイに常駐して画面の窓を出す。窓を閉じても動き続け、トレイの「終了」で止まる。
package gui

import (
	_ "embed"
	"log/slog"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed icon.png
var icon []byte

// App はトレイに常駐するアプリ。
type App struct {
	app    *application.App
	window *application.WebviewWindow
}

// New はアプリを作る。すでに動いていれば、そちらの窓を前に出してこのプロセスを終える。
func New(log *slog.Logger) (*App, error) {
	a := &App{}
	a.app = application.New(application.Options{
		Name:   "Agentic Andy",
		Logger: log,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "com.github.macrat.agentic-andy",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { a.show() },
		},
		Mac: application.MacOptions{ActivationPolicy: application.ActivationPolicyAccessory},
	})
	return a, nil
}

func (a *App) show() { a.window.Show().Focus() }

// Run は url を開く窓とトレイを出し、終了を選ぶか Quit を呼ぶまで戻らない。
func (a *App) Run(url string) error {
	a.window = a.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "Agentic Andy",
		Width:  1280,
		Height: 800,
		URL:    url,
	})
	a.window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		a.window.Hide()
		e.Cancel()
	})

	menu := a.app.NewMenu()
	menu.Add("開く").OnClick(func(*application.Context) { a.show() })
	menu.AddSeparator()
	menu.Add("終了").OnClick(func(*application.Context) { a.Quit() })
	tray := a.app.SystemTray.New()
	tray.SetIcon(icon)
	tray.SetTooltip("Agentic Andy")
	tray.SetMenu(menu)
	tray.OnClick(a.show)

	return a.app.Run()
}

// Quit はアプリを止める。
func (a *App) Quit() { a.app.Quit() }

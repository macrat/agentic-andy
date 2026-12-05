//go:build windows || darwin || linux

// Package gui は、システムトレイに常駐して画面の窓を出す。窓を閉じても動き続け、トレイの「終了」で止まる。
package gui

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

//go:embed icon.png
var icon []byte

// App はトレイに常駐するアプリ。
type App struct {
	log    *slog.Logger
	app    *application.App
	window *application.WebviewWindow
}

// New はアプリを作る。すでに動いていれば、そちらの窓を前に出してこのプロセスを終える。
func New(log *slog.Logger) (*App, error) {
	a := &App{log: log}
	// 画面は手元の API を開くだけで残すべきものはないので、WebView2 のデータはキャッシュのフォルダに置き、起動のたびに消す。
	// Wails は WebView2 の InPrivate を選べない。
	var webview string
	if dir, err := os.UserCacheDir(); err == nil && runtime.GOOS == "windows" {
		webview = filepath.Join(dir, "agentic-andy", "webview2")
	}
	a.app = application.New(application.Options{
		Name:   "Agentic Andy",
		Logger: log,
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID:               "com.github.macrat.agentic-andy",
			OnSecondInstanceLaunch: func(application.SecondInstanceData) { a.show() },
		},
		Mac:     application.MacOptions{ActivationPolicy: application.ActivationPolicyAccessory},
		Windows: application.WindowsOptions{WebviewUserDataPath: webview},
	})
	// 2 つ目の起動は application.New で終わるので、ここに来るのは 1 つ目だけ。まだ WebView2 は動いていない。
	// 前回のものは脇へ移し、消すのは窓を出すのを待たせずに裏で行う
	if webview != "" {
		if err := os.Rename(webview, webview+".old-"+rand.Text()); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		if err := os.MkdirAll(webview, 0o700); err != nil {
			return nil, err
		}
		go func() {
			old, _ := filepath.Glob(webview + ".old-*")
			for _, d := range old {
				if err := os.RemoveAll(d); err != nil {
					log.Warn("前回の画面のデータを消せません", "path", d, "error", err)
				}
			}
		}()
	}
	return a, nil
}

// show と、窓を閉じたときに隠すのは、どちらもメインのスレッドで行う。
// Wails は Show と Hide で窓の状態を鍵なしに書き換えるので、トレイ(Linux では D-Bus の受け手)から直に呼ぶと競合する。
func (a *App) show() { application.InvokeSync(func() { a.window.Show().Focus() }) }

// Run は url を開く窓とトレイを出し、終了を選ぶか Quit を呼ぶまで戻らない。
func (a *App) Run(url string, sched Scheduler) error {
	a.window = a.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:  "Agentic Andy",
		Width:  1280,
		Height: 800,
		URL:    url,
	})
	// 窓を閉じても止めない。トレイが出ていなければ隠すと戻せなくなるので、最小化にとどめる
	a.window.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		shown := trayShown()
		application.InvokeSync(func() {
			if shown {
				a.window.Hide()
			} else {
				a.window.Minimise()
			}
		})
	})

	menu := a.app.NewMenu()
	menu.Add("開く").OnClick(func(*application.Context) { a.show() })
	pause := menu.AddCheckbox("すべて一時停止", sched.SchedulerPaused())
	pause.OnClick(func(*application.Context) {
		if err := sched.SetSchedulerPaused(context.Background(), pause.Checked()); err != nil {
			a.log.Error("一時停止を切り替えられません", "error", err)
			pause.SetChecked(sched.SchedulerPaused())
		}
	})
	// 画面から切り替えたときもトレイに映す
	// 知らせは実行の経過でも届くので、値が変わったときだけメニューに触る
	notify, cancel := sched.Subscribe()
	done := make(chan struct{})
	defer func() {
		cancel()
		close(done)
	}()
	go func() {
		shown := sched.SchedulerPaused()
		for {
			select {
			case <-done:
				return
			case <-notify:
				if paused := sched.SchedulerPaused(); paused != shown {
					shown = paused
					pause.SetChecked(paused)
				}
			}
		}
	}()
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

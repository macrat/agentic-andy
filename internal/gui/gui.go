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
	"strings"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

//go:embed icon.png
var icon []byte

// App はトレイに常駐するアプリ。
type App struct {
	log    *slog.Logger
	app    *application.App
	window *application.WebviewWindow
	// url は窓が開く画面の URL。
	url string
	// notifier は OS の通知。使えるようになるまで nil。
	notifier atomic.Pointer[notifications.NotificationService]
}

// Notice は OS の通知。押すと窓を出して、画面の Path(/tasks/名前 など)を開く。
type Notice struct {
	// ID は通知を見分ける。同じ ID の通知は置き換わることがある。
	ID    string
	Title string
	Body  string
	Path  string
}

// Notify は OS の通知を出す。窓が前に出ていれば、見えているので出さない。
// OS の通知が使えない(macOS で .app に入っていない、Linux で通知を出す側がいないなど)ときや、使えるようになる前は出さない。
func (a *App) Notify(n Notice) {
	ns := a.notifier.Load()
	if ns == nil {
		a.log.Info("OS の通知を使えないので知らせません", "title", n.Title)
		return
	}
	if focused := application.InvokeSyncWithResult(func() bool { return a.window.IsVisible() && a.window.IsFocused() }); focused {
		return
	}
	err := ns.SendNotification(notifications.NotificationOptions{ID: n.ID, Title: n.Title, Body: n.Body, Data: map[string]any{"path": n.Path}})
	if err != nil {
		a.log.Warn("OS の通知を出せません", "title", n.Title, "error", err)
	}
}

// startNotifier は OS の通知を使い始める。使えなくてもアプリは動かす。
func (a *App) startNotifier(ctx context.Context) {
	ns := notifications.New()
	if err := ns.ServiceStartup(ctx, application.ServiceOptions{}); err != nil {
		a.log.Warn("OS の通知を使えません", "error", err)
		return
	}
	ns.OnNotificationResponse(func(r notifications.NotificationResult) {
		if r.Error != nil {
			a.log.Warn("通知への応答を読めません", "error", r.Error)
			return
		}
		path, _ := r.Response.UserInfo["path"].(string)
		a.open(path)
	})
	a.notifier.Store(ns)
}

// open は窓を出して、画面の path を開く。
func (a *App) open(path string) {
	a.show()
	if !strings.HasPrefix(path, "/") {
		return
	}
	// 画面は道筋をハッシュに持つ。画面は Wails の部品を読まないので、スクリプトを流し込まずに開き直す
	a.window.SetURL(a.url + "#" + path)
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
	a.url = url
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

	a.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go a.startNotifier(context.Background())
	})
	defer func() {
		if ns := a.notifier.Swap(nil); ns != nil {
			if err := ns.ServiceShutdown(); err != nil {
				a.log.Warn("OS の通知を止められません", "error", err)
			}
		}
	}()
	return a.app.Run()
}

// Quit はアプリを止める。
func (a *App) Quit() { a.app.Quit() }

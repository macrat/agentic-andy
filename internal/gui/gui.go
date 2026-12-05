// Package gui は画面のウィンドウと常駐(Windows はシステムトレイ、macOS はメニューバー、Linux はトレイがあればトレイ)。
// 画面のファイルはバイナリに埋め込み、ポートを開かずにウィンドウへ渡す。
package gui

import (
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

	"github.com/macrat/agentic-andy/frontend"
	"github.com/macrat/agentic-andy/internal/app"
)

//go:embed icon.png
var icon []byte

// Run は画面を出し、「終了」を選ぶまで戻らない。
func Run(a *app.App, lg *slog.Logger) error {
	assets, err := fs.Sub(frontend.Dist, "dist")
	if err != nil {
		return err
	}
	svc := &Service{a: a, tray: trayAvailable()}
	wa := application.New(application.Options{
		Name:     "Agentic Andy",
		Logger:   lg,
		Services: []application.Service{application.NewService(svc)},
		Assets:   application.AssetOptions{Handler: application.AssetFileServerFS(assets)},
		Mac:      application.MacOptions{ActivationPolicy: application.ActivationPolicyAccessory},
		Windows:  application.WindowsOptions{WebviewUserDataPath: webviewDataDir(lg)},
		// 画面のウィンドウを閉じても止めない。止めるのはトレイの「終了」(トレイがなければ画面の「終了」)だけ。
		ShouldQuit: func() bool { return true },
	})
	svc.files = dialogs{wa}
	svc.quit = wa.Quit
	win := wa.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Agentic Andy", Width: 1280, Height: 820, MinWidth: 720, MinHeight: 480, URL: "/",
		BackgroundColour: application.NewRGB(0x1f, 0x1f, 0x1f),
	})
	show := func() {
		win.Show()
		win.UnMinimise()
		win.Focus()
	}
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		// トレイがなければ、閉じても見失わないように最小化にとどめる。
		if svc.tray {
			win.Hide()
		} else {
			win.Minimise()
		}
	})

	menu := wa.NewMenu()
	menu.Add("開く").OnClick(func(*application.Context) { show() })
	pause := menu.AddCheckbox("一時停止", paused(a))
	pause.OnClick(func(*application.Context) {
		if err := a.SetPaused(pause.Checked()); err != nil {
			lg.Error("一時停止を切り替えられません", "err", err)
		}
	})
	menu.AddSeparator()
	menu.Add("終了").OnClick(func(*application.Context) { wa.Quit() })
	tray := wa.SystemTray.New()
	tray.SetIcon(icon)
	if runtime.GOOS == "darwin" {
		tray.SetTemplateIcon(icon)
	}
	tray.SetTooltip("Agentic Andy")
	tray.SetMenu(menu)
	tray.OnClick(show)

	unsub := a.Subscribe(func(topic string, data any) {
		if topic == app.TopicSettings {
			pause.SetChecked(paused(a))
		}
		wa.Event.Emit("andy", map[string]any{"topic": topic, "data": data})
	})
	defer unsub()
	return wa.Run()
}

func paused(a *app.App) bool {
	p, err := a.Paused()
	return err == nil && p
}

// webviewDataDir は WebView2(Windows)のデータの置き場所。画面に残すべきデータはないので、
// OS のキャッシュディレクトリに置き、起動のたびに前回のものを消す。
func webviewDataDir(lg *slog.Logger) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	dir = filepath.Join(dir, "AgenticAndy", "webview2")
	if err := os.Rename(dir, dir+".old-"+rand.Text()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		lg.Warn("前回の画面のデータを片付けられません", "err", err)
	}
	go func() {
		old, _ := filepath.Glob(dir + ".old-*")
		for _, d := range old {
			_ = os.RemoveAll(d)
		}
	}()
	return dir
}

type dialogs struct{ wa *application.App }

func (d dialogs) Save(title, filename string) (string, error) {
	return d.wa.Dialog.SaveFile().SetMessage(title).SetFilename(filename).PromptForSingleSelection()
}

func (d dialogs) Open(title string) (string, error) {
	return d.wa.Dialog.OpenFile().SetTitle(title).AddFilter("JSON", "*.json").PromptForSingleSelection()
}

// ShowError は起動できないことをダイアログで知らせる(GUI で起動したときは標準エラー出力が見えないため)。
func ShowError(msg string) {
	wa := application.New(application.Options{Name: "Agentic Andy"})
	wa.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		wa.Dialog.Error().SetTitle("Agentic Andy").SetMessage(msg).Show()
		wa.Quit()
	})
	_ = wa.Run()
}

// Package gui は画面のウィンドウと常駐(Windows はシステムトレイ、macOS はメニューバー、Linux はトレイがあればトレイ)。
// 画面のファイルはバイナリに埋め込み、ポートを開かずにウィンドウへ渡す。
package gui

import (
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"

	"github.com/macrat/agentic-andy/frontend"
	"github.com/macrat/agentic-andy/internal/app"
)

//go:embed icon.png
var icon []byte

// Run は画面を出し、終わるまで戻らない。relaunch は、OS の通知を押してアプリを起動し直すときに付ける引数。終わる前に exit.Close でデータフォルダを閉じる。
// 「終了」では閉じてからウィンドウを閉じ、閉じられなければダイアログで知らせる。OS から終了を求められたとき
// (ログアウト、macOS の Dock の「終了」、終了のシグナル)は、応える前に quitTimeout まで閉じ終えるのを待ち、
// 閉じられなかったことは exit.Record で次の起動に知らせる(macOS では Run から戻らずに終わるため)。
// closed は閉じ終えたか(閉じ終わらなければ、ロックを外さずにプロセスを終えてよい。仮の記録が次の起動で知らせる)。
// closeFailed は、閉じ終えて、閉じられなかったか(そのエラーは、見せたか残したか、残せなかったことを記録に書いてある)。
func Run(a *app.App, relaunch []string, exit Exit, lg *slog.Logger) (closed, closeFailed bool, err error) {
	c := newCloser(exit, lg)
	assets, err := fs.Sub(frontend.Dist, "dist")
	if err != nil {
		closed = c.end(closeTimeout)
		return closed, c.failed(), err
	}
	svc := &Service{a: a}
	// quitting はデータフォルダを閉じ始めたか。閉じ始めたあとは画面を出さない。
	// ended は ShouldQuit に応えたか(Windows では 2 度呼ばれる)。
	var quitting, ended atomic.Bool
	wa := application.New(application.Options{
		Name:     "Agentic Andy",
		Logger:   lg,
		Services: []application.Service{application.NewService(svc)},
		Assets:   application.AssetOptions{Handler: application.AssetFileServerFS(assets)},
		Windows:  application.WindowsOptions{WebviewUserDataPath: webviewDataDir(lg)},
		// 画面のウィンドウを閉じても止めない。終わる直前には(「終了」が閉じたあとでも、OS から求められたときでも)、
		// データフォルダを閉じ終えるのを待つ。
		ShouldQuit: func() bool {
			if ended.Swap(true) {
				return true
			}
			// closing は取らない(一時停止の切り替えが、ロックを持ったままメインスレッドでメニューを直すのを待ち合わせないため)。
			quitting.Store(true)
			c.end(quitTimeout)
			return true
		},
	})
	svc.files = dialogs{wa}
	win := wa.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "Agentic Andy", Width: 1280, Height: 820, MinWidth: 720, MinHeight: 480, URL: "/",
		BackgroundColour:   application.NewRGB(0x1f, 0x1f, 0x1f),
		UseApplicationMenu: true,
	})
	show := func() bool {
		if quitting.Load() {
			return false
		}
		win.Show()
		win.UnMinimise()
		win.Focus()
		if quitting.Load() { // 出している間に閉じ始めた(閉じ始めたほうが隠したあとに出したかもしれない)
			win.Hide()
			return false
		}
		return true
	}
	win.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		e.Cancel()
		// トレイがなければ、閉じても見失わないように最小化にとどめる(パネルが止まることもあるので、閉じるたびに確かめる)。
		if trayAvailable() {
			win.Hide()
		} else {
			win.Minimise()
		}
	})

	alerts := &alerter{ns: notifications.New(), show: show, relaunch: relaunch, record: exit.Record, ending: quitting.Load, lg: lg}
	wa.RegisterService(application.NewService(alerts))
	wa.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go alerts.ready(a.Alerts)
	})

	// macOS では Dock のアイコンを押すと、閉じたウィンドウをまた出す。
	wa.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(*application.ApplicationEvent) { show() })

	var syncPaused func()
	var showPaused func(bool)
	// closing は、一時停止の切り替えと「終了」を重ねないためのロック。OS からの終了とは重ねないので、
	// 閉じたあとの切り替えは App が断る。
	var closing sync.Mutex
	setPaused := func(on bool) {
		closing.Lock()
		defer closing.Unlock()
		if quitting.Load() {
			showPaused(!on) // データフォルダを閉じているので切り替えない。押して変わったチェックを戻す
			return
		}
		if err := a.SetPaused(on); err != nil {
			lg.Error("一時停止を切り替えられません", "err", err)
			if quitting.Load() { // 切り替えている間に OS から終了を求められたので、ダイアログは出さない
				showPaused(!on)
				return
			}
			syncPaused()
			go wa.Dialog.Error().SetTitle("Agentic Andy").SetMessage("一時停止を切り替えられません: " + err.Error()).Show()
		}
	}
	quit := func() {
		closing.Lock()
		first := quitting.CompareAndSwap(false, true)
		closing.Unlock()
		if !first {
			wa.Quit() // もう閉じ始めたので、終わるだけ(ShouldQuit が閉じ終えるのを待つ)
			return
		}
		win.Hide() // 閉じている間とその後に、画面からデータフォルダを使わせない
		if !c.wait(closeTimeout) {
			wa.Quit() // 閉じ終わらないまま残り続けない(ShouldQuit が仮の記録を残す)
			return
		}
		err := c.result()
		if err == nil {
			wa.Quit()
			return
		}
		lg.Error("データフォルダを正しく閉じられません", "err", err)
		// 見る前に OS から終了を求められたら、ShouldQuit が次の起動で知らせるよう残す。
		d := wa.Dialog.Error().SetTitle("Agentic Andy").SetMessage("データフォルダを正しく閉じられません: " + err.Error())
		end := d.AddButton("終了").OnClick(func() { c.ack(); wa.Quit() })
		d.SetDefaultButton(end).SetCancelButton(end) // どう閉じても終わる
		d.Show()
		if runtime.GOOS == "windows" {
			// Windows のダイアログは閉じるまで戻らず、ボタンの OnClick を呼ばない
			c.ack()
			wa.Quit()
		}
	}
	appMenu, menuPause := applicationMenu(setPaused, quit)
	wa.Menu.Set(appMenu)

	trayMenu := wa.NewMenu()
	trayMenu.Add("開く").OnClick(func(*application.Context) { show() })
	trayPause := trayMenu.AddCheckbox("一時停止", false)
	trayPause.OnClick(func(*application.Context) { setPaused(trayPause.Checked()) })
	trayMenu.AddSeparator()
	trayMenu.Add("終了").OnClick(func(*application.Context) { quit() })
	st := wa.SystemTray.New()
	st.SetIcon(icon)
	if runtime.GOOS == "darwin" {
		st.SetTemplateIcon(icon)
	}
	st.SetTooltip("Agentic Andy")
	st.SetMenu(trayMenu)
	st.OnClick(func() { show() })

	showPaused = func(p bool) {
		trayPause.SetChecked(p)
		menuPause.SetChecked(p)
	}
	syncPaused = func() {
		if quitting.Load() {
			return // データフォルダを閉じている
		}
		p, err := a.Paused()
		if err != nil {
			lg.Error("一時停止しているかを読めません", "err", err)
			p = true // スケジュールも止まっている
		}
		showPaused(p)
	}
	syncPaused()
	// 知らせはロックを持ったまま届くことがあるので、メインスレッドを待つもの(メニューと画面への伝達)は順に別の goroutine でする
	// (メインスレッドがデータフォルダを閉じるのにそのロックを待っていると、互いに待ち続けるため)。
	var later serial
	unsub := a.Subscribe(func(topic string, data any) {
		switch topic {
		case app.TopicSettings:
			later.do(syncPaused)
		case app.TopicAlerts:
			alerts.published(data)
		}
		later.do(func() { wa.Event.Emit("andy", map[string]any{"topic": topic, "data": data}) })
	})
	defer unsub()
	// 終了のシグナルは、画面が終わるまで受ける(終わったあとは、ふつうに終わる)。
	started := make(chan struct{})
	start := sync.OnceFunc(func() { close(started) })
	wa.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) { start() })
	stop := quitOnSignals(wa, started, c.interrupt)
	err = wa.Run()
	stop()
	// 画面が閉じずに終わったときも閉じる。閉じ終わらなければ、仮の記録を残して呼んだ側に任せる。
	quitting.Store(true)
	closed = c.end(closeTimeout)
	return closed, c.failed(), err
}

// serial は、渡した関数を渡した順に、呼んだ側を待たせずに別の goroutine で実行する。
type serial struct {
	mu      sync.Mutex
	queue   []func()
	running bool
}

func (s *serial) do(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, fn)
	if !s.running {
		s.running = true
		go s.run()
	}
}

func (s *serial) run() {
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.running = false
			s.mu.Unlock()
			return
		}
		fn := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		fn()
	}
}

// applicationMenu はウィンドウのメニュー(macOS では画面上端のメニュー)。どの OS でも、そのOSのアプリでふつうの場所に「終了」を置く。
// 返す 2 つめは「一時停止」の項目。
func applicationMenu(setPaused func(bool), quit func()) (*application.Menu, *application.MenuItem) {
	m := application.NewMenu()
	var top *application.Menu
	if runtime.GOOS == "darwin" {
		top = m.AddSubmenu("Agentic Andy")
		role(top, application.About, "Agentic Andy について")
		top.AddSeparator()
	} else {
		top = m.AddSubmenu("ファイル")
	}
	pause := top.AddCheckbox("一時停止", false)
	pause.OnClick(func(*application.Context) { setPaused(pause.Checked()) })
	top.AddSeparator()
	if runtime.GOOS == "darwin" {
		role(top, application.Hide, "Agentic Andy を隠す")
		role(top, application.HideOthers, "ほかを隠す")
		role(top, application.UnHide, "すべてを表示")
		top.AddSeparator()
		top.Add("Agentic Andy を終了").SetAccelerator("CmdOrCtrl+q").OnClick(func(*application.Context) { quit() })
	} else {
		top.Add("終了").SetAccelerator("CmdOrCtrl+q").OnClick(func(*application.Context) { quit() })
	}

	edit := m.AddSubmenu("編集")
	role(edit, application.Undo, "元に戻す")
	role(edit, application.Redo, "やり直す")
	edit.AddSeparator()
	role(edit, application.Cut, "切り取り")
	role(edit, application.Copy, "コピー")
	role(edit, application.Paste, "貼り付け")
	role(edit, application.SelectAll, "すべてを選択")

	if runtime.GOOS == "darwin" {
		win := m.AddSubmenu("ウィンドウ")
		role(win, application.Minimise, "しまう")
		role(win, application.CloseWindow, "閉じる")
	}
	return m, pause
}

// role は OS の標準の動きをする項目を、日本語の名前で足す。
func role(m *application.Menu, r application.Role, label string) {
	m.AddRole(r)
	if it := m.FindByRole(r); it != nil {
		it.SetLabel(label)
	}
}

// webviewDataDir は WebView2(Windows)のデータの置き場所。画面に残すべきデータはないので、
// OS のキャッシュディレクトリに置き、起動のたびに前回のものを消す。
func webviewDataDir(lg *slog.Logger) string {
	if runtime.GOOS != "windows" {
		return ""
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		lg.Warn("画面のデータの置き場所を決められないので、WebView2 の既定の場所に置きます", "err", err)
		return ""
	}
	dir = filepath.Join(dir, "AgenticAndy", "webview2")
	if err := os.Rename(dir, dir+".old-"+rand.Text()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		lg.Warn("前回の画面のデータを片付けられません", "err", err)
	}
	go func() {
		old, err := filepath.Glob(dir + ".old-*")
		if err != nil {
			lg.Warn("前回の画面のデータを探せません", "err", err)
		}
		for _, d := range old {
			if err := os.RemoveAll(d); err != nil {
				lg.Warn("前回の画面のデータを消せません", "err", err)
			}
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

// ShowError は起動できないことを、標準エラー出力とダイアログで知らせる(GUI で起動したときは標準エラー出力が見えないため)。
// 画面を出したあと(Wails のアプリは 1 つの実行で 1 度しか動かせない)などで、ダイアログを出せなければ false を返す。
func ShowError(msg string) bool {
	fmt.Fprintln(os.Stderr, "andy:", msg)
	if application.Get() != nil {
		return false
	}
	wa := application.New(application.Options{Name: "Agentic Andy"})
	wa.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		d := wa.Dialog.Error().SetTitle("Agentic Andy").SetMessage(msg)
		ok := d.AddButton("OK").OnClick(wa.Quit)
		d.SetDefaultButton(ok).SetCancelButton(ok) // どう閉じても終わる
		d.Show()
		if runtime.GOOS == "windows" {
			// Windows のダイアログは閉じるまで戻らず、ボタンの OnClick を呼ばない。ほかの OS では Show は待たない
			wa.Quit()
		}
	})
	if err := wa.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "andy: ダイアログを出せません:", err)
		return false
	}
	return true
}

//go:build !server

package gui

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// quitOnSignals は、OS からシグナルで終了を求められたとき(Linux のログアウトなど)も「終了」と同じく終わらせる
// (ShouldQuit がデータフォルダを閉じ終えるまで待つ)。返す関数で受け取るのをやめる。
func quitOnSignals(wa *application.App) func() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			wa.Quit()
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sig)
		close(done)
	}
}

//go:build !server

package gui

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// quitOnSignals は、OS からシグナルで終了を求められたとき(Linux のログアウトなど)も「終了」と同じく終わらせる
// (ShouldQuit がデータフォルダを閉じ終えるのを待つ)。起動する前に届いたものは、起動してから(started)終わらせる。
// 2 度目のシグナルでは、待たずにすぐ終わる。返す関数で受けるのをやめ、ふつうに終わるように戻す。
func quitOnSignals(wa *application.App, started <-chan struct{}) (stop func()) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup で起動したときは、端末を閉じても終わらない
		sigs = append(sigs, syscall.SIGHUP)
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	done := make(chan struct{})
	go func() {
		quitting := false
		for {
			select {
			case <-ch:
				if quitting {
					os.Exit(1)
				}
				quitting = true
				go func() {
					select {
					case <-started:
						wa.Quit()
					case <-done:
					}
				}()
			case <-done:
				return
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}

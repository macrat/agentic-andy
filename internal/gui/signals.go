//go:build !server

package gui

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// quitOnSignals は、OS からシグナルで終了を求められたとき(Linux のログアウトなど)も「終了」と同じく終わらせる
// (ShouldQuit がデータフォルダを閉じ終えるのを待つ)。起動する前に届いたものは、起動してから(started)終わらせる。
// 終わる途中にもう一度 Ctrl+C(os.Interrupt)が届くか、シグナルが 3 度届いたら、force で仮の記録を残してから
// 待たずに終わる(ログアウトで続けて届く SIGTERM と SIGHUP では終わらない)。返す関数で受けるのをやめ、ふつうに終わるように戻す。
func quitOnSignals(wa *application.App, started <-chan struct{}, force func()) (stop func()) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup で起動したときは、端末を閉じても終わらない
		sigs = append(sigs, syscall.SIGHUP)
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	done := make(chan struct{})
	go func() {
		quitting, interrupts, all := false, 0, 0
		for {
			select {
			case sig := <-ch:
				all++
				if sig == os.Interrupt {
					interrupts++
				}
				if quitting {
					if interrupts >= 2 || all >= 3 {
						forced := make(chan struct{})
						go func() { force(); close(forced) }()
						select { // 仮の記録を書けずに止まっていても、待ちすぎない
						case <-forced:
						case <-time.After(time.Second):
						}
						os.Exit(1)
					}
					continue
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

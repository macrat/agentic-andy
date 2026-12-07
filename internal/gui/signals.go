//go:build !server

package gui

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// quitOnSignals は、OS からシグナルで終了を求められたとき(Linux のログアウトなど)も「終了」と同じく終わらせる
// (ShouldQuit がデータフォルダを閉じ終えるのを待つ)。続けて届いたシグナルでは、閉じている途中で終わらない
// (閉じ終わるのを待つ長さには限りがある)。シグナルは、プロセスが終わるまで受け取り続ける。
func quitOnSignals(wa *application.App) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup で起動したときは、端末を閉じても終わらない
		sigs = append(sigs, syscall.SIGHUP)
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, sigs...)
	go func() {
		<-ch
		go func() {
			for range ch { // 閉じている途中のシグナルは受け流す
			}
		}()
		wa.Quit()
	}()
}

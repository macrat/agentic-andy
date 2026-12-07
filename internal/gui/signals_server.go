//go:build server

package gui

import "github.com/wailsapp/wails/v3/pkg/application"

// quitOnSignals は何もしない(サーバーモードでは Wails がシグナルを受けて終わる)。
func quitOnSignals(*application.App, <-chan struct{}, func()) (stop func()) { return func() {} }

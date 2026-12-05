//go:build !purego

package gui

// Linux の画面は、GTK と WebKitGTK を実行時に読み込む Wails の purego 版で作る。
// cgo で結びつけると、それらのない機械では画面を使わない andy serve まで起動できなくなる。
var _ = Linuxでは_go_コマンドに_tags_purego_を付ける

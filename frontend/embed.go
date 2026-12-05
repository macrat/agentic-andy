// Package frontend は画面のファイル。npm run build で dist に作り、バイナリに埋め込む。
package frontend

import "embed"

//go:embed all:dist
var Dist embed.FS

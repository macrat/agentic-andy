// Package frontend は画面のファイル。npm run build で dist に書き出したものを実行ファイルに埋め込む。
package frontend

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files は dist の中身。
var Files, _ = fs.Sub(dist, "dist")

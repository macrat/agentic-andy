// Package web は、画面のファイルと API を 1 つのオリジンで出す http.Handler。
// GUI の窓の中でも、ヘッドレスのサーバーをブラウザで開いたときも同じものを使う。
package web

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Handler は /api/ の下を api に、それ以外を files に渡す。
// 画面は URL のパスで画面を切り替えるので、files になく拡張子もないパスには index.html を返す。
func Handler(api http.Handler, files fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	static := http.FileServerFS(files)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "画面のファイルは読むだけです", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		if _, err := fs.Stat(files, name); errors.Is(err, fs.ErrNotExist) && path.Ext(name) == "" {
			http.ServeFileFS(w, r, files, "index.html")
			return
		}
		static.ServeHTTP(w, r)
	})
	return mux
}

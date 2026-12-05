package browser

import (
	"cmp"
	"os"
	"strings"
)

// utf8Locale は、ロケールが UTF-8 でないときに Chrome に足す環境変数を返す。
// そのままだと Chrome は ASCII 以外を含むパスのプロファイル(日本語のユーザー名のデータフォルダなど)を
// 読み書きできず、localStorage が残らないうえ、閉じるのに 5 秒ほどかかる。文字の扱いだけを UTF-8 にする。
func utf8Locale() string {
	name := "LC_CTYPE"
	if os.Getenv("LC_ALL") != "" {
		name = "LC_ALL" // LC_CTYPE より強いので、こちらを上書きする
	}
	v := strings.ToLower(cmp.Or(os.Getenv("LC_ALL"), os.Getenv("LC_CTYPE"), os.Getenv("LANG")))
	if strings.Contains(v, "utf-8") || strings.Contains(v, "utf8") {
		return ""
	}
	return name + "=C.UTF-8"
}

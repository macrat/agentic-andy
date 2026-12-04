// Package origin は Web のオリジン(scheme://host[:port])を扱う。
// シナリオで開けるページも、秘密情報を引ける先も、同じ決まりのオリジンで表す。
package origin

import (
	"fmt"
	"net/url"
	"strings"
)

// Of は http か https の URL のオリジンを、小文字にそろえて返す。
func Of(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("http か https の URL ではありません: %s", raw)
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

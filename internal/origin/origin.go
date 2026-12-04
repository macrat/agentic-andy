// Package origin は Web のオリジン(scheme://host[:port])を扱う。
// シナリオで開けるページも、秘密情報を引ける先も、同じ決まりのオリジンで表す。
package origin

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

var defaultPort = map[string]string{"http": "80", "https": "443"}

// Of は http か https の URL のオリジンを、ブラウザと同じ形(小文字、国際化ドメイン名は Punycode、既定のポートは省く)で返す。
func Of(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || defaultPort[u.Scheme] == "" || u.Hostname() == "" {
		return "", fmt.Errorf("http か https の URL ではありません: %s", raw)
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) == nil {
		if host, err = idna.Lookup.ToASCII(host); err != nil {
			return "", fmt.Errorf("ホスト名が読めません: %s: %w", raw, err)
		}
	}
	if p := u.Port(); p != "" && p != defaultPort[u.Scheme] {
		host = net.JoinHostPort(host, p)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return u.Scheme + "://" + host, nil
}

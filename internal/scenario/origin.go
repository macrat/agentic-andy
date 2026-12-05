package scenario

import (
	"fmt"
	"net/url"
	"strings"
)

// OriginOf は URL のオリジン(scheme://host[:port])を返す。http と https だけを受け付ける。
func OriginOf(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("URL %q を読めません: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("URL %q は http か https でなければなりません", raw)
	}
	if u.Host == "" {
		return "", fmt.Errorf("URL %q にホストがありません", raw)
	}
	host := strings.ToLower(u.Host)
	if p := u.Port(); (scheme == "https" && p == "443") || (scheme == "http" && p == "80") {
		host = strings.ToLower(u.Hostname())
	}
	return scheme + "://" + host, nil
}

// ValidOriginPattern はオリジンのパターン(https://*.example.com など)を確かめる。
func ValidOriginPattern(p string) error {
	if strings.ContainsAny(p, "?[]\\") {
		return fmt.Errorf("オリジン %q に使えない文字があります(使えるワイルドカードは * だけ)", p)
	}
	o, err := OriginOf(strings.ReplaceAll(p, "*", "x"))
	if err != nil {
		return err
	}
	if o != strings.ReplaceAll(strings.ToLower(p), "*", "x") {
		return fmt.Errorf("%q はオリジン(scheme://host[:port])ではありません", p)
	}
	return nil
}

package browser

import (
	"context"
	"fmt"
	"strings"

	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/chromedp"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// maxAttr は、書き出す属性の値の長さの上限。data: URL などの長い値で HTML が埋まらないようにする。
const maxAttr = 200

// Inspect は、開いているページの URL・タイトルと、セレクタを考える材料になるよう整えた HTML を書き出す。
func (s *session) Inspect(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	tab, cancelTab := context.WithCancel(s.ctx)
	defer cancelTab()
	defer context.AfterFunc(ctx, cancelTab)()
	u, err := chromedp.Run(tab, chromedp.Location())
	if err != nil {
		return "", err
	}
	title, err := chromedp.Run(tab, chromedp.Title())
	if err != nil {
		return "", err
	}
	doc, err := chromedp.Call(tab, dom.GetDocument, dom.GetDocumentParams{})
	if err != nil {
		return "", err
	}
	res, err := chromedp.Call(tab, dom.GetOuterHTML, dom.GetOuterHTMLParams{NodeID: doc.Root.NodeID})
	if err != nil {
		return "", err
	}
	cleaned, err := cleanHTML(res.OuterHTML)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("URL: %s\nタイトル: %s\nHTML:\n%s", u, title, cleaned), nil
}

// cleanHTML は、ページの構造と文章とセレクタに使える属性だけを残す。
// スクリプト・スタイル・SVG の中身・コメント・style と on* の属性・パスワード欄の値を除き、空白を詰める。
func cleanHTML(raw string) (string, error) {
	root, err := html.Parse(strings.NewReader(raw))
	if err != nil {
		return "", err
	}
	clean(root)
	var b strings.Builder
	if err := html.Render(&b, root); err != nil {
		return "", err
	}
	return b.String(), nil
}

func clean(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch {
		case c.Type == html.CommentNode, c.Type == html.DoctypeNode:
			n.RemoveChild(c)
		case c.Type == html.ElementNode && dropped(c.DataAtom):
			n.RemoveChild(c)
		case c.Type == html.TextNode:
			c.Data = collapse(c.Data)
			if c.Data == "" || c.Data == " " && (c.PrevSibling == nil || c.NextSibling == nil) {
				n.RemoveChild(c)
			}
		case c.Type == html.ElementNode:
			c.Attr = attrs(c)
			if c.DataAtom == atom.Svg {
				// 中身はアイコンの線なので、要素があることだけを残す。
				for g := c.FirstChild; g != nil; g = c.FirstChild {
					c.RemoveChild(g)
				}
			}
			clean(c)
		}
		c = next
	}
}

func dropped(a atom.Atom) bool {
	switch a {
	case atom.Script, atom.Style, atom.Noscript, atom.Template, atom.Link, atom.Meta, atom.Base:
		return true
	}
	return false
}

func attrs(n *html.Node) []html.Attribute {
	password := n.DataAtom == atom.Input && strings.EqualFold(attr(n, "type"), "password")
	var out []html.Attribute
	for _, a := range n.Attr {
		k := strings.ToLower(a.Key)
		if k == "style" || strings.HasPrefix(k, "on") || password && k == "value" {
			continue
		}
		if r := []rune(a.Val); len(r) > maxAttr {
			a.Val = string(r[:maxAttr]) + "…"
		}
		out = append(out, a)
	}
	return out
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

// collapse は続く空白を 1 つにする。
func collapse(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

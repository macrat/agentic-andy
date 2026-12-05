// Package browser は OS に入っているブラウザ(Chrome、なければ Edge)を操作する。
// 開けるのはシナリオの origins の中だけで、外へのページ遷移はポップアップのものも含めて送る前に止める。
// 開いている URL と Cookie を実行ごとに保存し、再開時はそこから開き直す。
// クリックと入力の前には、要素がただ 1 つに決まり、見えていて、有効で、(クリックなら)動いておらずほかの要素に覆われていないことを待つ。
package browser

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/op"
)

var str = op.NonEmptyString

// Family はブラウザの操作。
var Family = op.Family{
	Section:        "browser",
	SettingsSchema: settingsSchema,
	Specs: []*op.Spec{
		{
			Name:      "browser.open",
			Traceless: true,
			Output:    "null",
			Browser:   true,
			URL:       "url",
			Args:      []*op.Arg{{Name: "url", Schema: str, Description: "開く URL。今のページからの相対でもよい"}},
			Run:       open,
		},
		{
			Name:     "browser.click",
			Output:   "null",
			Browser:  true,
			Effect:   true,
			Navigate: "navigate",
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "クリックする要素の CSS セレクタ。ただ 1 つの要素に一致すること"},
				{Name: "navigate", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "boolean"},
					Description: "ログイン・検索・ページ移動のように、読むために押すなら true。試しに動かすときも押す。確定や送信のボタンには付けない"},
				{Name: "fill", Kind: op.Fill, Optional: true, Schema: map[string]any{"type": "string"},
					Description: "クリックの前に、書いた順に入力する。selector は入力する欄の CSS セレクタ(ただ 1 つの要素に一致すること)。入力と送信を 1 つの操作として記録する。秘密情報は入力するページのオリジンで引く"},
			},
			Run: click,
		},
		{
			Name:      "browser.read",
			Traceless: true,
			Output:    "all が true なら一致したすべての値の配列、そうでなければ最初の値(なければ null)",
			Browser:   true,
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "読む要素の CSS セレクタ"},
				{Name: "attribute", Kind: op.Literal, Optional: true, Schema: str, Description: "省くとテキストを読む"},
				{Name: "all", Kind: op.Literal, Optional: true, Schema: map[string]any{"type": "boolean"}},
			},
			Run: read,
		},
		{
			Name:      "browser.download",
			Traceless: true,
			Output:    "保存したパス",
			Browser:   true,
			Args: []*op.Arg{
				{Name: "selector", Schema: str, Description: "クリックするとダウンロードが始まる要素の CSS セレクタ。ただ 1 つの要素に一致すること"},
				{Name: "path", Schema: str, Description: "保存する、作業フォルダからのパス。フォルダがなければ作る"},
			},
			Run: download,
		},
	},
}

func open(ctx context.Context, c *op.Call) (any, error) {
	s, err := use(ctx, c.Env)
	if err != nil {
		return nil, err
	}
	return nil, s.do(ctx, func(ctx context.Context) error {
		u, err := url.Parse(c.String("url"))
		if err != nil {
			return err
		}
		if !u.IsAbs() {
			cur, err := chromedp.Run(ctx, chromedp.Location())
			if err != nil {
				return err
			}
			base, err := url.Parse(cur)
			if err != nil {
				return err
			}
			u = base.ResolveReference(u)
		}
		return s.navigate(ctx, u.String())
	})
}

func click(ctx context.Context, c *op.Call) (any, error) {
	s, err := use(ctx, c.Env)
	if err != nil {
		return nil, err
	}
	return nil, s.do(ctx, func(ctx context.Context) error {
		for _, f := range op.FillFields(c.Args["fill"]) {
			if err := s.fill(ctx, c, f.Selector, f.Value); err != nil {
				return err
			}
		}
		return s.click(ctx, c.String("selector"))
	})
}

func read(ctx context.Context, c *op.Call) (any, error) {
	s, err := use(ctx, c.Env)
	if err != nil {
		return nil, err
	}
	var r result
	err = s.do(ctx, func(ctx context.Context) error {
		r, err = eval(ctx, s, "read", c.String("selector"), c.Args["attribute"], nil)
		return err
	})
	values := r.Values
	switch {
	case err != nil:
		return nil, err
	case c.Args["all"] == true:
		return values, nil
	case len(values) == 0:
		return nil, nil
	}
	return values[0], nil
}

func download(ctx context.Context, c *op.Call) (any, error) {
	s, err := use(ctx, c.Env)
	if err != nil {
		return nil, err
	}
	p := c.String("path")
	return p, s.do(ctx, func(ctx context.Context) error {
		bctx, cancel := context.WithTimeout(ctx, waitTimeout)
		defer cancel()
		begins := chromedp.BrowserEvents(bctx, browser.DownloadWillBegin)
		progress := chromedp.BrowserEvents(ctx, browser.DownloadProgress)
		if err := s.click(ctx, c.String("selector")); err != nil {
			return err
		}
		var guid string
		for ev, err := range begins {
			if err != nil {
				return errors.New("クリックしてもダウンロードが始まりません")
			}
			guid = ev.GUID
			break
		}
		for ev, err := range progress {
			if err != nil {
				return err
			}
			if ev.GUID != guid {
				continue
			}
			if ev.State == browser.DownloadProgressStateCanceled {
				return errors.New("ダウンロードが止まりました")
			}
			if ev.State == browser.DownloadProgressStateCompleted {
				break
			}
		}
		return move(filepath.Join(s.dl, guid), c.Env.Workdir, p)
	})
}

// move はダウンロードしたファイルを作業フォルダの p へ移す。
func move(src string, root *os.Root, p string) error {
	if err := op.MkdirParent(root, p); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer os.Remove(src)
	defer in.Close()
	out, err := root.Create(p)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

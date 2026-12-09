package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	. "github.com/macrat/agentic-andy/internal/scenario"
	str "github.com/macrat/agentic-andy/internal/text"
)

// Ops はブラウザの操作。
func Ops() []*engine.Op {
	return []*engine.Op{open, click, press, hover, typeText, selectOption, check, text, texts, attr, links, items, html, table, wait,
		currentURL, back, forward, reload, download, screenshot, upload}
}

// poolPages は、開いているページで行き来できるオリジン。ページを開いていなければない。
const poolPages = "browser"

// onPage は、ページを開いているかを確かめて、行き来できるオリジンを返す。
func onPage(c *OpCheck) []string {
	o := c.Pool(poolPages)
	if o == nil {
		c.Errorf("ページを開いていません。先に browser.open を使ってください")
	}
	return o
}

func sendToPage(c *OpCheck, data ...Value) {
	for _, o := range onPage(c) {
		c.Send(o, data...)
	}
}

func readFromPage(c *OpCheck, t *Type) {
	for _, o := range onPage(c) {
		c.Read(o, t)
	}
}

var pageInfo = TObject(map[string]*Type{"url": TString, "title": TString})

var open = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.open",
		Summary: "ブラウザでページを開く。以後のページ移動は origins の中だけに限られる",
		Output:  pageInfo,
		Doc: `origins はページが行き来できるオリジンの一覧(例: ["https://example.com", "https://*.example.com"])。` +
			"url を固定で書くときは省略でき、そのときは url のオリジンだけになる。url を式で渡すときは必ず書く。" +
			"同じ実行の中で何度開いても同じタブで開き、クッキーやログインの状態は残る(origins は開くたびに置き換わる)。" +
			fmt.Sprintf("要素を指すブラウザの操作は、要素が現れるまで %d 秒待ち、現れなければ失敗する(すべての要素を読む操作は待たない)。", int(opTimeout.Seconds())),
		Args: []ArgSpec{{Name: "url", Type: TString, Required: true},
			{Name: "origins", Type: TArray(TString), Literal: true}},
		Analyze: func(c *OpCheck) *Type {
			origins, ok := engine.StringList(c.Lit("origins"))
			if c.IsLit("origins") && !ok {
				c.Errorf("origins はオリジンの文字列の配列にしてください")
				return pageInfo
			}
			for _, o := range origins {
				if err := ValidOriginPattern(o); err != nil {
					c.Errorf("origins: %v", err)
				}
			}
			if u, isLit := c.LitString("url"); isLit {
				o, err := OriginOf(u)
				if err != nil {
					c.Errorf("url: %v", err)
					return pageInfo
				}
				if origins == nil {
					origins = []string{o}
				} else if !matchAny(origins, o) {
					c.Errorf("url のオリジン %s が origins に入っていません", o)
				}
			} else if origins == nil {
				c.Errorf("url を式で渡すときは、行き来できるオリジンを origins に書いてください")
				return pageInfo
			}
			c.SetPool(poolPages, origins)
			for _, o := range origins {
				c.Send(o, c.Arg("url"))
				c.Read(o, pageInfo)
			}
			return pageInfo
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		u, err := engine.ArgString(args, "url")
		if err != nil {
			return nil, err
		}
		o, err := OriginOf(u)
		if err != nil {
			return nil, err
		}
		origins, _ := engine.StringList(args["origins"])
		if origins == nil {
			origins = []string{o}
		}
		if !matchAny(origins, o) {
			return nil, fmt.Errorf("url のオリジン %s は、許可したオリジン %s に入っていません", o, strings.Join(origins, ", "))
		}
		s, err := get(c)
		if err != nil {
			return nil, err
		}
		s.setAllowed(origins)
		if err := s.run(ctx, chromedp.Navigate(u)); err != nil {
			return nil, err
		}
		return info(ctx, s)
	},
}

func info(ctx context.Context, s *session) (any, error) {
	loc, err := runValue(ctx, s, chromedp.Location())
	if err != nil {
		return nil, err
	}
	title, err := runValue(ctx, s, chromedp.Title())
	if err != nil {
		return nil, err
	}
	return map[string]any{"url": loc, "title": title}, nil
}

var typeText = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.type",
		Summary: "入力欄に文字を入れる。秘密情報は secret で名前を指して入れる(値はシナリオに現れない)",
		Doc: `text か secret のどちらかを渡す。secret は {"origin": "https://example.com", "name": "password"} の形で、` +
			"そのオリジンのページにだけ入力できる。clear が真なら、入れる前に中身を消す。",
		Args: []ArgSpec{selectorArg, {Name: "text", Type: TString},
			{Name: "secret", Type: TObject(map[string]*Type{"origin": TString, "name": TString}), Literal: true},
			{Name: "clear", Type: TBool, Literal: true}},
		Analyze: func(c *OpCheck) *Type {
			if c.Has("text") == c.Has("secret") {
				c.Errorf("text か secret のどちらか一方を渡してください")
				return nil
			}
			if c.Has("secret") {
				origin, name, err := secretArg(c.Lit("secret"))
				if err != nil {
					c.Errorf("%v", err)
					return nil
				}
				if pages := onPage(c); pages != nil && !matchAny(pages, origin) {
					c.Errorf("秘密情報のオリジン %s は、開いているページのオリジン(%s)に入っていません", origin, strings.Join(pages, ", "))
				}
				c.Secret(origin, name)
				for _, o := range onPage(c) {
					if MatchDest(o, origin) {
						c.Send(origin, Value{Type: TString, Sources: []string{SrcSecret(origin, name)}})
					}
				}
				return nil
			}
			sendToPage(c, c.Arg("text"))
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		var value string
		if sec, ok := args["secret"]; ok {
			origin, name, err := secretArg(sec)
			if err != nil {
				return nil, err
			}
			page, err := s.origin(ctx)
			if err != nil {
				return nil, err
			}
			if page != origin {
				return nil, fmt.Errorf("秘密情報 %s は %s のページにだけ入力できます(今のページは %s)", name, origin, page)
			}
			if value, err = c.Env.Services.Secret(origin, name); err != nil {
				return nil, err
			}
		} else if value, err = engine.ArgString(args, "text"); err != nil {
			return nil, err
		}
		// 改行は 1 つの Enter にする(Windows の改行 \r\n は、そのままでは Enter を 2 回押す)。
		value = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(value)
		clear, _ := args["clear"].(bool)
		return nil, s.run(ctx, focus(sel), chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
			if strings.ContainsAny(value, "\r\n") {
				// 1 行の入力欄では改行が Enter になり、フォームを送ってしまう(送ったことを記録しないまま)。
				// 入れられないなら、消す前に断る。
				multiline, err := chromedp.Evaluate[bool](fmt.Sprintf(`(e => e.localName === "textarea" || e.isContentEditable)(%s)`, sel.one()))(ctx, t)
				if err != nil {
					return err
				}
				if !multiline {
					return fmt.Errorf("%s は 1 行の入力欄なので、改行を含む文字は入れられません(送るときは browser.press で Enter を押してください)", sel)
				}
			}
			if clear {
				// 人が消したときと同じく input を起こす。chromedp.Clear は空の textarea で失敗するため使わない。
				ok, err := chromedp.Evaluate[bool](fmt.Sprintf(`(e => {
					const editable = e.isContentEditable;
					if (!editable && !("value" in e)) return false;
					if ((editable ? e.textContent : e.value) !== "") {
						if (editable) e.textContent = ""; else e.value = "";
						e.dispatchEvent(new (e.ownerDocument.defaultView.Event)("input", {bubbles: true}));
					}
					return true;
				})(%s)`, sel.one()))(ctx, t)
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("%s は入力欄ではありません", sel)
				}
			}
			_, err := chromedp.KeyEvent(value)(ctx, t)
			return err
		}))
	},
}

func secretArg(v any) (origin, name string, err error) {
	m, ok := v.(map[string]any)
	if ok {
		origin, _ = m["origin"].(string)
		name, _ = m["name"].(string)
	}
	if !ok || origin == "" || name == "" {
		return "", "", errors.New(`secret は {"origin": "...", "name": "..."} の形で書いてください`)
	}
	o, err := OriginOf(origin)
	if err != nil {
		return "", "", err
	}
	if o != origin {
		return "", "", fmt.Errorf("secret の origin は %s のようにオリジンだけを書いてください", o)
	}
	return origin, name, nil
}

var text = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.text",
		Summary: "要素の文字を読む(入力欄は入っている値、選択欄は選んでいる選択肢の文字)。要素が現れるまで待つ",
		Output:  TString,
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TString)
			return TString
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		// 待ってから読むまでに要素が消えたら(すぐ消える知らせなど)、また待つ。
		for range 3 {
			if err := s.run(ctx, chromedp.WaitVisible(sel.one())); err != nil {
				return nil, err
			}
			v, err := runValue(ctx, s, chromedp.Evaluate[*string](fmt.Sprintf("(e => e ? (%s)(e) : null)(%s)", textJS, sel.one())))
			if err != nil {
				return nil, err
			}
			if v != nil {
				return *v, nil
			}
		}
		return nil, fmt.Errorf("%s は、現れても読む前に消えてしまいます", sel)
	},
}

// textJS は、要素の画面に出ている文字を返す関数。入力欄は入っている値、選択欄は選んでいる選択肢の文字。
const textJS = `(e => e.localName === "input" || e.localName === "textarea" ? e.value :
	e.localName === "select" ? (e.selectedOptions[0]?.text ?? "") : e.innerText)`

// noWaitDoc は、当てはまるすべての要素を読む操作(evalAll)の説明。
const noWaitDoc = "要素が現れるのを待たずに、今あるものを読む(なければ空の配列)。後から読み込まれる要素は、browser.wait で現れるのを待ってから読む。"

// evalAll はセレクタに当てはまるすべての要素について、式 expr(要素は e)の値を集める。
func evalAll(ctx context.Context, c *engine.Call, args map[string]any, expr string) (any, error) {
	sel, err := selector(args)
	if err != nil {
		return nil, err
	}
	s, err := opened(c)
	if err != nil {
		return nil, err
	}
	v, err := runValue(ctx, s, chromedp.Evaluate[[]any](sel.eachJS(expr)))
	if v == nil {
		v = []any{}
	}
	return v, err
}

// itemField は browser.items の fields の 1 つ: 要素の中の CSS セレクタ(空なら要素そのもの)と、読む属性(空なら文字)。
type itemField struct {
	Selector string `json:"selector"`
	Attr     string `json:"attr,omitempty"`
}

// itemFields は fields を読む。値は CSS セレクタの文字列か、{"selector", "attr"}。
func itemFields(v any) (map[string]itemField, error) {
	m, ok := v.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, errors.New("fields は、名前から読むものへのオブジェクトにしてください")
	}
	out := map[string]itemField{}
	for name, f := range m {
		switch f := f.(type) {
		case string:
			out[name] = itemField{Selector: f}
		case map[string]any:
			sel, _ := f["selector"].(string)
			attr, ok := f["attr"].(string)
			if !ok || attr == "" {
				return nil, fmt.Errorf("fields の %s の attr は、空でない文字列にしてください", name)
			}
			out[name] = itemField{Selector: sel, Attr: attr}
		default:
			return nil, fmt.Errorf("fields の %s は、CSS セレクタの文字列か {\"selector\", \"attr\"} にしてください", name)
		}
	}
	return out, nil
}

var items = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.items",
		Summary: "セレクタに当てはまる要素(一覧の 1 件ずつ)から、fields に書いた値をまとめて読み、オブジェクトの配列で返す",
		Doc: `fields は {"名前": 読むもの}。読むものは、要素の中の CSS セレクタ(その要素の文字を読む。"" なら要素そのもの)か、` +
			`{"selector": "CSS セレクタ", "attr": "属性の名前"}(属性の値を読む。href と src は絶対 URL)。` +
			`例: {"title": "h2", "date": "time", "url": {"selector": "a", "attr": "href"}}。中に当てはまる要素がなければ null。` + noWaitDoc,
		Output:    TArray(TMap(Union(TString, TNull))),
		OutputDoc: "fields の名前をキーにしたオブジェクトの配列",
		Args: []ArgSpec{selectorArg,
			{Name: "fields", Type: TMap(TUnknown), Required: true, Literal: true, Doc: "名前から読むものへのオブジェクト"}},
		Analyze: func(c *OpCheck) *Type {
			fields, err := itemFields(c.Lit("fields"))
			if err != nil {
				c.Errorf("%v", err)
				return nil
			}
			fs := map[string]*Type{}
			for name := range fields {
				fs[name] = Union(TString, TNull)
			}
			t := TArray(TObject(fs))
			readFromPage(c, t)
			return t
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		fields, err := itemFields(args["fields"])
		if err != nil {
			return nil, err
		}
		q, _ := json.Marshal(fields)
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		// text= で指したのは文字を持ついちばん内側の要素なので、要素そのものの属性は、その属性を持つ外側の要素から読む。
		js := fmt.Sprintf(`((fields, lift) => {
			const read = (e, f) => {
				let t = f.selector === "" ? e : e.querySelector(f.selector);
				if (t && lift && f.selector === "" && f.attr) t = t.closest("[" + CSS.escape(f.attr) + "]") ?? t;
				if (!t) return null;
				if (!f.attr) return %s(t);
				if (f.attr === "href" || f.attr === "src") return t[f.attr] || null;
				return t.getAttribute(f.attr);
			};
			return Object.fromEntries(Object.entries(fields).map(([k, f]) => [k, read(e, f)]));
		})(%s, %t)`, textJS, q, sel.kind == "text")
		return evalAll(ctx, c, args, js)
	},
}

// htmlMax は browser.html が返す HTML の最大の文字数。
const htmlMax = 50000

// htmlJS は、要素の HTML から、構造を調べるのに要らない script・style・svg の中身とコメントを除いたもの。
const htmlJS = `(e) => {
  const c = e.cloneNode(true);
  c.querySelectorAll("script, style, svg, noscript").forEach((x) => x.replaceChildren());
  const w = document.createTreeWalker(c, NodeFilter.SHOW_COMMENT);
  const cs = [];
  while (w.nextNode()) cs.push(w.currentNode);
  cs.forEach((x) => x.remove());
  return c.outerHTML;
}`

var html = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.html",
		Summary: "要素の HTML を読む。ページの構造を調べて、セレクタの書き方を決めるのに使う",
		Output:  TString,
		Doc: fmt.Sprintf(`ページ全体は selector に "html" か "body" を書く。script・style・svg の中身とコメントは除く。`+
			`%d 文字を超える部分は省き、省いた文字数を末尾に書く。`, htmlMax),
		Args: []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TString)
			return TString
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		if err := s.run(ctx, chromedp.WaitReady(sel.one())); err != nil {
			return nil, err
		}
		h, err := runValue(ctx, s, chromedp.Evaluate[string](fmt.Sprintf("(%s)(%s)", htmlJS, sel.one())))
		if err != nil {
			return nil, err
		}
		if r := []rune(h); len(r) > htmlMax {
			h = string(r[:htmlMax]) + fmt.Sprintf("\n…(以下 %d 文字を省きました)", len(r)-htmlMax)
		}
		return h, nil
	},
}

var texts = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.texts",
		Summary: "当てはまるすべての要素の文字を、配列で読む(入力欄は入っている値)",
		Output:  TArray(TString),
		Doc:     noWaitDoc,
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TArray(TString))
			return TArray(TString)
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		return evalAll(ctx, c, args, textJS+"(e)")
	},
}

var attr = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.attr",
		Summary: "セレクタに当てはまるすべての要素の属性の値を、配列で読む(属性がなければ null)",
		Output:  TArray(Union(TString, TNull)),
		Doc:     noWaitDoc,
		Args:    []ArgSpec{selectorArg, {Name: "name", Type: TString, Required: true}},
		Analyze: func(c *OpCheck) *Type {
			t := TArray(Union(TString, TNull))
			readFromPage(c, t)
			return t
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		name, err := engine.ArgString(args, "name")
		if err != nil {
			return nil, err
		}
		q, _ := json.Marshal(name)
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		if sel.kind == "text" { // 文字を持ついちばん内側の要素なので、その属性を持つ外側の要素から読む
			return evalAll(ctx, c, args, fmt.Sprintf(`(e.closest("[" + CSS.escape(%s) + "]") ?? e).getAttribute(%s)`, q, q))
		}
		return evalAll(ctx, c, args, fmt.Sprintf("e.getAttribute(%s)", q))
	},
}

var links = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.links",
		Summary: "セレクタに当てはまるすべてのリンク(a 要素。中の要素を指せばそれを含むリンク)の行き先を、絶対 URL の配列で読む",
		Output:  TArray(TString),
		Doc:     noWaitDoc,
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TArray(TString))
			return TArray(TString)
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		// 指した要素を含むリンク(text= ならリンクの中の文字の要素)の行き先。リンクでない要素は飛ばす。
		v, err := evalAll(ctx, c, args, `e.closest("a[href], area[href]")?.href ?? null`)
		if err != nil {
			return nil, err
		}
		return slices.DeleteFunc(v.([]any), func(x any) bool { return x == nil }), nil
	},
}

var currentURL = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.url",
		Summary: "今のページの URL とタイトル",
		Output:  pageInfo,
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, pageInfo)
			return pageInfo
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		return info(ctx, s)
	},
}

var pathArg = ArgSpec{Name: "path", Type: TString, Doc: "保存先(作業フォルダの中の相対パス)"}

var download = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.download",
		Summary: "要素をクリックしてファイルをダウンロードし、作業フォルダに保存したパスを返す",
		Output:  TString,
		Doc:     "path を省略すると downloads/ の下に、サイトが示したファイル名で保存する(同じ名前があれば「名前 (2).pdf」のように番号を付ける)。",
		Args:    []ArgSpec{selectorArg, pathArg},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("selector"))
			readFromPage(c, TString)
			c.AddPool(PoolFile, c.Pool(poolPages))
			return TString
		},
	},
	Sends: true, // クリックでフォームを送ることもあるので、再開で二度クリックしない
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		dctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		begins := chromedp.BrowserEvents(dctx, browser.DownloadWillBegin)
		progress := chromedp.BrowserEvents(dctx, browser.DownloadProgress)
		origin, err := s.origin(ctx)
		if err != nil {
			return nil, err
		}
		sent := chromedp.Func(func(context.Context, *chromedp.Target) error {
			c.Sent(origin, "ダウンロードのために "+sel.String()+" をクリックしました")
			return nil
		})
		find, click := clickOn(sel)
		if err := s.run(ctx, find, sent, click); err != nil {
			return nil, err
		}
		var begin browser.EventDownloadWillBegin
		for ev, err := range begins {
			if err != nil {
				return nil, s.explain(fmt.Errorf("ダウンロードが始まりませんでした: %w", err))
			}
			begin = ev
			break
		}
		for ev, err := range progress {
			if err != nil {
				return nil, fmt.Errorf("ダウンロードが終わりませんでした: %w", err)
			}
			if ev.GUID != begin.GUID {
				continue
			}
			if ev.State == browser.DownloadProgressStateCanceled {
				return nil, errors.New("ダウンロードが取り消されました")
			}
			if ev.State == browser.DownloadProgressStateCompleted {
				break
			}
		}
		dest, _ := engine.ArgString(args, "path")
		if dest == "" {
			if dest, err = freeName(c, "downloads/"+safeName(begin.SuggestedFilename)); err != nil {
				return nil, err
			}
		}
		return moveIntoWork(c, filepath.Join(s.downloads, begin.GUID), dest)
	},
}

// safeName はサイトが示したファイル名から、パスの区切りなどを取り除く。
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 0x20 {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(name, ". ")
	if name == "" {
		return "download"
	}
	return name
}

// freeName は、作業フォルダにまだない名前を返す。同じ名前があれば、ブラウザと同じく「名前 (2).pdf」のように番号を付ける
// (どのページの PDF も同じ名前で落ちてくるサイトで、前に落としたものを上書きしないため)。
func freeName(c *engine.Call, name string) (string, error) {
	root, err := core.OpenWork(c)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for n := 1; ; n++ {
		try := str.Numbered(name, n)
		if _, err := root.Stat(try); errors.Is(err, os.ErrNotExist) {
			return try, nil
		} else if err != nil {
			return "", err
		}
	}
}

func moveIntoWork(c *engine.Call, src, dest string) (any, error) {
	dest, err := core.CleanPath(dest)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return nil, err
	}
	_ = os.Remove(src)
	return core.WriteWork(c, dest, data)
}

var screenshot = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.screenshot",
		Summary: "今のページの画面を PNG で作業フォルダに保存し、そのパスを返す。llm.chat の images に渡すと LLM が画面を見られる",
		Output:  TString,
		Args:    []ArgSpec{pathArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TString)
			c.AddPool(PoolFile, c.Pool(poolPages))
			return TString
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		png, err := runValue(ctx, s, chromedp.CaptureScreenshot())
		if err != nil {
			return nil, err
		}
		dest, _ := engine.ArgString(args, "path")
		if dest == "" {
			dest = fmt.Sprintf("screenshots/%s-%d.png", c.Step, time.Now().UnixNano())
		}
		if dest, err = core.CleanPath(dest); err != nil {
			return nil, err
		}
		return core.WriteWork(c, dest, png)
	},
}

var upload = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.upload",
		Summary: "ファイルの入力欄(input type=file)に、作業フォルダのファイルを選ぶ",
		Args:    []ArgSpec{selectorArg, {Name: "path", Type: TString, Required: true}},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, Value{Type: TString, Sources: append(c.Arg("path").Sources, c.Pool(PoolFile)...)})
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		p, err := engine.ArgString(args, "path")
		if err != nil {
			return nil, err
		}
		if p, err = core.CleanPath(p); err != nil {
			return nil, err
		}
		// シンボリックリンクで作業フォルダの外のファイルを渡さないように、実体のパスを確かめる。
		work, err := filepath.EvalSymlinks(c.Env.WorkDir)
		if err != nil {
			return nil, err
		}
		full, err := filepath.EvalSymlinks(filepath.Join(work, filepath.FromSlash(p)))
		if err != nil {
			return nil, err
		}
		if rel, err := filepath.Rel(work, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("パス %q は作業フォルダの外を指しています", p)
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		return nil, s.run(ctx, chromedp.SetUploadFiles(sel.one(), []string{full}))
	},
}

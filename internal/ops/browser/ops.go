package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

// Ops はブラウザの操作。
func Ops() []*engine.Op {
	return []*engine.Op{open, click, press, typeText, selectOption, text, texts, attr, links, wait, currentURL, back,
		download, screenshot, upload}
}

// poolPages は、開いているページで行き来できるオリジン。ページを開いていなければない。
const poolPages = "browser"

var selectorArg = ArgSpec{Name: "selector", Type: TString, Required: true, Doc: "CSS セレクタ"}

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

func selector(args map[string]any) (chromedp.CSS, error) {
	s, err := engine.ArgString(args, "selector")
	if err == nil && s == "" {
		err = errors.New("selector が空です")
	}
	return chromedp.CSS(s), err
}

var pageInfo = TObject(map[string]*Type{"url": TString, "title": TString})

var open = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.open",
		Summary: "ブラウザでページを開く。以後のページ移動は origins の中だけに限られる",
		Doc: `origins はページが行き来できるオリジンの一覧(例: ["https://example.com", "https://*.example.com"])。` +
			"url を固定で書くときは省略でき、そのときは url のオリジンだけになる。url を式で渡すときは必ず書く。",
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

var click = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.click",
		Summary: "要素をクリックする。フォームの送信になることがあるので、送信として記録する",
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("selector"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		origin, err := s.origin(ctx)
		if err != nil {
			return nil, err
		}
		return nil, s.runSettled(ctx, chromedp.Click(sel), func() { c.Sent(origin, "クリック: "+string(sel)) })
	},
}

// keys は browser.press で押せるキー。
var keys = map[string]string{"Enter": kb.Enter, "Tab": kb.Tab, "Escape": kb.Escape, "Space": " ",
	"ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown, "Backspace": kb.Backspace}

var press = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.press",
		Summary: "要素でキーを押す。検索欄で Enter を押して送るときなどに使う。フォームの送信になることがあるので、送信として記録する",
		Doc:     "key は Enter・Tab・Escape・Space・ArrowUp・ArrowDown・Backspace のどれか。",
		Args:    []ArgSpec{selectorArg, {Name: "key", Type: TString, Required: true, Literal: true}},
		Analyze: func(c *OpCheck) *Type {
			if k, _ := c.LitString("key"); keys[k] == "" {
				c.Errorf("key %q は押せません(Enter・Tab・Escape・Space・ArrowUp・ArrowDown・Backspace のどれか)", k)
			}
			sendToPage(c, c.Arg("selector"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		name, _ := engine.ArgString(args, "key")
		key := keys[name]
		if key == "" {
			return nil, fmt.Errorf("key %q は押せません", name)
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		origin, err := s.origin(ctx)
		if err != nil {
			return nil, err
		}
		return nil, s.runSettled(ctx, chromedp.SendKeys(sel, key), func() { c.Sent(origin, name+" キー: "+string(sel)) })
	},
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
		var steps []chromedp.Action[chromedp.Void]
		if clear, _ := args["clear"].(bool); clear {
			steps = append(steps, chromedp.Clear(sel))
		}
		steps = append(steps, chromedp.SendKeys(sel, value))
		return nil, s.run(ctx, steps...)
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

var selectOption = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.select",
		Summary: "選択欄(select)の値を選ぶ",
		Args:    []ArgSpec{selectorArg, {Name: "value", Type: TString, Required: true, Doc: "option の value"}},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("value"))
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		value, err := engine.ArgString(args, "value")
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		return nil, s.run(ctx, chromedp.SetValue(sel, value))
	},
}

var text = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.text",
		Summary: "セレクタに当てはまる最初の要素の文字を読む。要素が現れるまで待つ",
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
		return runValue(ctx, s, chromedp.Text(sel))
	},
}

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
	q, _ := json.Marshal(string(sel))
	js := fmt.Sprintf(`Array.from(document.querySelectorAll(%s)).map(e => %s)`, q, expr)
	v, err := runValue(ctx, s, chromedp.Evaluate[[]any](js))
	if v == nil {
		v = []any{}
	}
	return v, err
}

var texts = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.texts",
		Summary: "セレクタに当てはまるすべての要素の文字を、配列で読む(待たない)",
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TArray(TString))
			return TArray(TString)
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		return evalAll(ctx, c, args, "e.innerText")
	},
}

var attr = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.attr",
		Summary: "セレクタに当てはまるすべての要素の属性の値を、配列で読む(属性がなければ null)",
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
		return evalAll(ctx, c, args, fmt.Sprintf("e.getAttribute(%s)", q))
	},
}

var links = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.links",
		Summary: "セレクタに当てはまるすべてのリンク(a 要素)の行き先を、絶対 URL の配列で読む",
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			readFromPage(c, TArray(TString))
			return TArray(TString)
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		return evalAll(ctx, c, args, "e.href")
	},
}

var wait = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.wait",
		Summary: "セレクタに当てはまる要素が表示されるまで待つ(最大 30 秒)",
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			onPage(c)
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
		return nil, s.run(ctx, chromedp.WaitVisible(sel))
	},
}

var currentURL = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.url",
		Summary: "今のページの URL とタイトル",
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

var back = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.back",
		Summary: "前のページに戻る",
		Analyze: func(c *OpCheck) *Type {
			onPage(c)
			return pageInfo
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		if err := s.run(ctx, chromedp.NavigateBack()); err != nil {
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
		Doc:     "path を省略すると downloads/ の下に、サイトが示したファイル名で保存する(同じ名前があれば「名前 (2).pdf」のように番号を付ける)。",
		Args:    []ArgSpec{selectorArg, pathArg},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("selector"))
			readFromPage(c, TString)
			c.AddPool(PoolFile, c.Pool(poolPages))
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
		dctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		begins := chromedp.BrowserEvents(dctx, browser.DownloadWillBegin)
		progress := chromedp.BrowserEvents(dctx, browser.DownloadProgress)
		if err := s.run(ctx, chromedp.Click(sel)); err != nil {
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
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for n, try := 2, name; ; n++ {
		if _, err := root.Stat(try); errors.Is(err, os.ErrNotExist) {
			return try, nil
		} else if err != nil {
			return "", err
		}
		try = fmt.Sprintf("%s (%d)%s", base, n, ext)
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
		return nil, s.run(ctx, chromedp.SetUploadFiles(sel, []string{full}))
	},
}

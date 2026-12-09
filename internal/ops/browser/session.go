// Package browser は、OS にインストールされたブラウザ(Chrome か Edge)を操作する操作。
//
// ページは browser.open で決めたオリジンの中だけを行き来できる。ほかのオリジンへのページ移動は止める。
package browser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
)

// opTimeout は 1 つの操作が要素を待つ時間の上限。
const opTimeout = 30 * time.Second

type session struct {
	ctx         context.Context
	cancel      context.CancelFunc
	allocCancel context.CancelFunc
	profile     string
	downloads   string

	mu      sync.Mutex
	allowed []string
	blocked string // 止めたページの読み込みのエラー(次の操作のエラーとして返す)
	// blockedFrames は、止めた iframe の読み込み(iframe ごとの URL)。働きかけて移動した iframe のものだけを
	// エラーにする(runSettled)。
	blockedFrames map[cdp.FrameID]string
	// noResend は、履歴の移動と読み込み直しで移る先のページの URL。その URL への最初の読み込みがフォームの
	// 送信(POST)なら、送信のやり直しなので止める(そのあとにページが自分で送るフォームは止めない)。
	noResend string
	trouble  error                                // ページの見張りやダイアログへの答えで起きたエラー(次の操作のエラーとして返す)
	dialog   dialogAnswer                         // 次に出るダイアログへの答え
	dialogs  []*page.EventJavascriptDialogOpening // 出たダイアログ(takeDialogs で読むまで)
}

// dialogAnswer は、ページが出したダイアログ(alert・confirm・prompt)への答え。既定は閉じる(キャンセル)。
type dialogAnswer struct {
	accept bool
	text   string // prompt に入れる文字
}

const resourceKey = "browser"

func get(c *engine.Call) (*session, error) {
	r, err := c.Env.Resource(resourceKey, func() (io.Closer, error) {
		return start(c.Env.BrowserVisible)
	})
	if err != nil {
		return nil, err
	}
	return r.(*session), nil
}

// opened は browser.open のあとのセッションを返す。
func opened(c *engine.Call) (*session, error) {
	s, err := get(c)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.allowed == nil {
		return nil, errors.New("ページを開いていません。先に browser.open を使ってください")
	}
	return s, nil
}

// FindBrowser は OS にインストールされた Chrome か Edge を探す。
func FindBrowser() (string, error) {
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			base := os.Getenv(env)
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, `Google\Chrome\Application\chrome.exe`),
				filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`))
		}
	case "darwin":
		bases := []string{"/Applications"}
		if home, err := os.UserHomeDir(); err == nil { // ホームが分からなければ、/Applications だけを探す
			bases = append(bases, filepath.Join(home, "Applications"))
		}
		for _, base := range bases {
			candidates = append(candidates,
				filepath.Join(base, "Google Chrome.app/Contents/MacOS/Google Chrome"),
				filepath.Join(base, "Microsoft Edge.app/Contents/MacOS/Microsoft Edge"),
				filepath.Join(base, "Chromium.app/Contents/MacOS/Chromium"))
		}
	default:
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
			"microsoft-edge", "microsoft-edge-stable", "/snap/bin/chromium"} {
			if p, err := exec.LookPath(name); err == nil {
				candidates = append(candidates, p)
			}
		}
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("Chrome か Edge が見つかりません。どちらかをインストールしてください")
}

func start(visible bool) (*session, error) {
	path, err := FindBrowser()
	if err != nil {
		return nil, err
	}
	profile, err := os.MkdirTemp("", "andy-browser-")
	if err != nil {
		return nil, err
	}
	downloads, err := os.MkdirTemp("", "andy-download-")
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(profile))
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.UserDataDir(profile),
		// 戻るでキャッシュからページを出すと読み込みが起きず、browser.back が読み込みを待ち続ける。
		chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,BackForwardCache"),
		// 新しいタブやウィンドウを開かせない。開いたタブは許可したオリジンの制限の外で読み込まれ、
		// フォームの送信なら入れたデータが許可していないサイトへ届いてしまう。
		chromedp.Flag("block-new-web-contents", true))
	if visible {
		opts = append(opts, chromedp.VisibleWindow)
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		// Chrome は root ではサンドボックスを使えず、無効にしないと起動しない。
		opts = append(opts, chromedp.NoSandbox)
	}
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancel := chromedp.NewContext(allocCtx)
	s := &session{ctx: ctx, cancel: cancel, allocCancel: allocCancel, profile: profile, downloads: downloads}
	if err := s.init(); err != nil {
		return nil, errors.Join(fmt.Errorf("ブラウザを起動できません: %w", err), s.Close())
	}
	return s, nil
}

func (s *session) init() error {
	if err := chromedp.Do(s.ctx); err != nil {
		return err
	}
	paused := chromedp.Events(s.ctx, fetch.RequestPaused)
	if _, err := chromedp.Call(s.ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{
		{URLPattern: "*", ResourceType: network.ResourceTypeDocument},
	}}); err != nil {
		return err
	}
	go s.guard(paused)
	// 新しいタブで開くリンク・フォーム・window.open を、同じタブで開くようにする(新しいタブは開かせないため)。
	if _, err := chromedp.Call(s.ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: sameTabJS}); err != nil {
		return err
	}
	if err := chromedp.Listen(s.ctx, func(ev any) {
		if d, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			s.mu.Lock()
			ans := s.dialog
			if d.Type == page.DialogTypeBeforeunload {
				// 「このページを離れますか」は、離れる。断るとクリックしたリンクやフォームの送信が止まるため。
				ans = dialogAnswer{accept: true}
			} else {
				s.dialogs = append(s.dialogs, d)
			}
			s.mu.Unlock()
			// Listen の中ではコマンドを送れないので、別の goroutine で答える。
			go func() {
				_, err := chromedp.Call(s.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: ans.accept, PromptText: ans.text})
				if err != nil && strings.Contains(err.Error(), "No dialog is showing") {
					return // 答える前に、ページの移動などでダイアログが閉じた
				}
				s.fail("ページのダイアログに答えられません", err)
			}()
		}
	}); err != nil {
		return err
	}
	_, err := chromedp.CallBrowser(s.ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior: browser.SetDownloadBehaviorBehaviorAllowAndName, DownloadPath: s.downloads, EventsEnabled: new(true)})
	return err
}

// sameTabJS は、新しいタブで開くはずのリンクとフォームを同じタブで開くスクリプト。
const sameTabJS = `(() => {
	// 開く先が新しいウィンドウになるもの(_blank か、どのフレームの名前でもないもの)だけを同じタブにする
	// (_top、_parent、iframe の名前を指すものは、そのまま指した所で開く)。
	const frameNamed = t => {
		try {
			const top = window.top;
			for (let i = 0; i < top.frames.length; i++) if (top.frames[i] === top.frames[t]) return true;
		} catch {}
		try {
			for (let w = window; ; w = w.parent) {
				if (w.name === t || w.document.querySelector("iframe[name=\"" + CSS.escape(t) + "\"], frame[name=\"" + CSS.escape(t) + "\"]")) return true;
				if (w === w.parent) return false;
			}
		} catch { return false }
	};
	const opensNew = t => {
		const k = String(t || "").toLowerCase();
		if (k === "" || k === "_self" || k === "_top" || k === "_parent") return false;
		return k === "_blank" || !frameNamed(t);
	};
	// target を書いていなければ、base 要素の target で開く。
	const targetOf = e => e.hasAttribute("target") ? e.target : (document.querySelector("base[target]")?.target ?? "");
	const self = e => { if (e && opensNew(targetOf(e))) e.target = "_self" };
	// Shift や Ctrl を押しながらのクリックと、リンクの中ボタンのクリックは新しいウィンドウで開くので、同じタブで開く。
	// 右クリックは何も開かない。
	for (const type of ["click", "auxclick"]) document.addEventListener(type, e => {
		if (e.button !== 0 && e.button !== 1) return;
		const keys = e.ctrlKey || e.shiftKey || e.metaKey || e.altKey;
		const a = e.target.closest && e.target.closest("a[href], area[href]");
		const b = e.target.closest && e.target.closest("button, input[type=submit], input[type=image]");
		if (a) {
			if (e.button === 0 && !keys) return self(a);
			e.preventDefault();
			location.assign(a.href);
		} else if (b && b.form && b.type !== "button" && b.type !== "reset" && e.button === 0 && keys) {
			e.preventDefault();
			b.form.requestSubmit(b);
		}
	}, true);
	document.addEventListener("submit", e => {
		self(e.target);
		if (e.submitter && opensNew(e.submitter.formTarget)) e.submitter.formTarget = "_self";
	}, true);
	const submit = HTMLFormElement.prototype.submit;
	HTMLFormElement.prototype.submit = function () { self(this); return submit.call(this) };
	// 新しいウィンドウを開く代わりに、同じタブで開いて、代わりのウィンドウを返す(開くページがなければ、あとで
	// URL を入れたときに同じタブで開く。書き込みは今のページに届かない、どこにも出ない文書にする)。
	// フレームの名前・_self・_top・_parent を指すものは、そのまま指した所で開く。
	const open = window.open;
	window.open = function (url, target, features) {
		if (target && !opensNew(target)) return open.call(this, url, target, features);
		const go = u => location.assign(String(u));
		const loc = { assign: go, replace: go, set href(u) { go(u) }, get href() { return "about:blank" } };
		const w = { closed: false, opener: window, document: document.implementation.createHTMLDocument(""),
			close() {}, focus() {}, blur() {}, print() {}, postMessage() {} };
		Object.defineProperty(w, "location", { get: () => loc, set: go });
		if (url && String(url) !== "about:blank") go(url);
		return w;
	};
})()`

// guard は、許したオリジンの外へのページ移動を止める。
func (s *session) guard(paused iter.Seq2[fetch.EventRequestPaused, error]) {
	for ev, err := range paused {
		if err != nil {
			s.fail("許可していないオリジンへのページ移動を止める見張りが止まりました", err)
			return
		}
		origin, oerr := scenario.OriginOf(ev.Request.URL)
		s.mu.Lock()
		ok := oerr == nil && matchAny(s.allowed, origin)
		// ページの中の iframe(広告や埋め込み)は、許さなければ読み込まないだけにする(操作の失敗にしない)。
		if !ok && s.isTop(ev.FrameID) {
			s.blocked = "許可していないオリジンへのページ移動を止めました: " + ev.Request.URL
		} else if !ok {
			if s.blockedFrames == nil {
				s.blockedFrames = map[cdp.FrameID]string{}
			}
			s.blockedFrames[ev.FrameID] = ev.Request.URL
		} else if ok && s.noResend != "" && ev.Request.URL == s.noResend && s.isTop(ev.FrameID) {
			// 移る先のページの最初の読み込みだけを見る(そのページが自分で送るフォームは止めない)。
			s.noResend = ""
			if ev.Request.Method == "POST" {
				ok, s.blocked = false, "フォームの送信をやり直すことになるので、ページの読み込みを止めました: "+ev.Request.URL
			}
		}
		s.mu.Unlock()
		// 答えられないのは、読み込みが取り消されたか、ブラウザとの接続が切れたとき。前者は誰も待たず、後者は次の操作がエラーになる。
		if ok {
			_, _ = chromedp.Call(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
		} else {
			_, _ = chromedp.Call(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		}
	}
}

// isTop は、frame がタブのページそのもの(iframe でない)か。
func (s *session) isTop(frame cdp.FrameID) bool {
	return string(frame) == string(chromedp.FromContext(s.ctx).Target.TargetID)
}

func matchAny(patterns []string, origin string) bool {
	for _, p := range patterns {
		if scenario.MatchDest(p, origin) {
			return true
		}
	}
	return false
}

func (s *session) setAllowed(origins []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.allowed = origins
	s.blocked, s.blockedFrames = "", nil
}

// takeBlockedFrame は、frames のうち読み込みを止めた iframe があればその URL を返し、止めた iframe を忘れる。
func (s *session) takeBlockedFrame(frames []cdp.FrameID) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer clear(s.blockedFrames)
	for _, f := range frames {
		if u, ok := s.blockedFrames[f]; ok {
			return u
		}
	}
	return ""
}

// withoutResend は、履歴を offset だけ移る(0 なら読み込み直す)f の間、移る先のページへのフォームの送信を
// やり直させない。
func (s *session) withoutResend(ctx context.Context, offset int64, f func() error) error {
	tctx, cancel := s.opContext(ctx)
	h, err := chromedp.Call(tctx, page.GetNavigationHistory, cdp.Empty{})
	cancel()
	if err != nil {
		return s.explain(err)
	}
	target := ""
	if i := h.CurrentIndex + offset; i >= 0 && i < int64(len(h.Entries)) {
		target, _, _ = strings.Cut(h.Entries[i].URL, "#") // 読み込みの URL は # から後ろを持たない
	}
	s.mu.Lock()
	s.noResend = target
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.noResend = ""
		s.mu.Unlock()
	}()
	return f()
}

// takeBlocked は、止めたページの読み込みがあればそのエラーを返して忘れる。
func (s *session) takeBlocked() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.blocked
	s.blocked = ""
	return b
}

// run は操作の呼び出しの文脈で、時間の上限を付けてブラウザの操作をする。
func (s *session) run(ctx context.Context, steps ...chromedp.Action[chromedp.Void]) error {
	if err := s.takeTrouble(); err != nil {
		return err
	}
	return s.explain(s.do(ctx, steps...))
}

// do は、時間の上限を付けてブラウザの操作をする。エラーの説明はしない(explain)。
func (s *session) do(ctx context.Context, steps ...chromedp.Action[chromedp.Void]) error {
	tctx, cancel := s.opContext(ctx)
	defer cancel()
	return chromedp.Do(tctx, steps...)
}

// opContext は、ブラウザの操作に使う文脈。時間の上限を付け、操作の呼び出しの ctx が終わったら操作を止める。
func (s *session) opContext(ctx context.Context) (context.Context, context.CancelFunc) {
	tctx, cancel := context.WithTimeout(s.ctx, opTimeout)
	stop := context.AfterFunc(ctx, cancel)
	return tctx, func() { stop(); cancel() }
}

// answerDialogs は、ダイアログへの答えを決め、それまでに出たダイアログを忘れる。
func (s *session) answerDialogs(a dialogAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dialog, s.dialogs = a, nil
}

// takeDialogs は、出たダイアログを返して忘れ、答えを既定(閉じる)に戻す。
func (s *session) takeDialogs() []*page.EventJavascriptDialogOpening {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dialogs
	s.dialog, s.dialogs = dialogAnswer{}, nil
	return d
}

// navigationGrace は、クリックのあとにページの読み込みが始まるのを待つ時間。
const navigationGrace = 300 * time.Millisecond

// runSettled は、find(ページを変えない下調べ。nil でもよい)のあとで sending を呼んでから send をし、
// それでページの読み込みが始まったら、読み込みが終わるまで待つ。
// フォームの送信やリンクのクリックのあと、次のステップが前のページを読まないようにする。
// sending は働きかける前に呼ぶ。働きかけの途中で失敗しても、ページには届いているかもしれないため(再開で二重に送らない)。
func (s *session) runSettled(ctx context.Context, find, send chromedp.Action[chromedp.Void], sending func()) error {
	lctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	var mu sync.Mutex
	// 見るのは、ページそのものと、移動を頼んだ iframe の読み込みだけ(スクロールで読み込み始める iframe などは、
	// 働きかけたことによらないため)。
	moved := map[cdp.FrameID]bool{}
	watched := func(f cdp.FrameID) bool { return s.isTop(f) || moved[f] }
	// 働きかける前からあったフレーム。働きかけで開いたページの JavaScript が足した iframe(広告など)の移動は、
	// 働きかけによらないので見ない。
	existed := map[cdp.FrameID]bool{}
	loading := map[cdp.FrameID]bool{}
	requested := map[cdp.FrameID]bool{} // 移動を頼んだのに、まだ読み込みを始めていないフレーム
	started := false
	changed := make(chan struct{}, 1)
	if err := chromedp.Listen(lctx, func(ev any) {
		mu.Lock()
		defer mu.Unlock()
		switch ev := ev.(type) {
		case *page.EventFrameRequestedNavigation:
			// 足した iframe が初めて読み込むのは、移動を頼んだのではない。
			if ev.Disposition != page.ClientNavigationDispositionCurrentTab || ev.Reason == page.ClientNavigationReasonInitialFrameNavigation ||
				!s.isTop(ev.FrameID) && !existed[ev.FrameID] {
				return
			}
			moved[ev.FrameID], requested[ev.FrameID], started = true, true, true
		case *page.EventFrameStartedLoading:
			if !watched(ev.FrameID) {
				return
			}
			started, loading[ev.FrameID] = true, true
			delete(requested, ev.FrameID)
		case *page.EventFrameStoppedLoading:
			delete(loading, ev.FrameID)
		case *page.EventFrameDetached: // 読み込みの途中で外された iframe は、読み込みを終えない
			delete(loading, ev.FrameID)
			delete(requested, ev.FrameID)
		case *page.EventNavigatedWithinDocument: // ページの中の移動(#...)は読み込まない
			if !watched(ev.FrameID) {
				return
			}
			delete(requested, ev.FrameID)
		default:
			return
		}
		select {
		case changed <- struct{}{}:
		default:
		}
	}); err != nil {
		return err
	}
	if err := s.takeTrouble(); err != nil {
		return err
	}
	tctx, tcancel := s.opContext(ctx)
	tree, err := chromedp.Call(tctx, page.GetFrameTree, cdp.Empty{})
	tcancel()
	if err != nil {
		return s.explain(err)
	}
	mu.Lock()
	for todo := []*page.FrameTree{tree.FrameTree}; len(todo) > 0; todo = todo[1:] {
		existed[todo[0].Frame.ID] = true
		todo = append(todo, todo[0].ChildFrames...)
	}
	mu.Unlock()
	s.takeBlockedFrame(nil) // 働きかける前に止めた iframe は、この働きかけによらない
	// finish は、働きかけて移動した iframe を止めていれば、そのエラーを返す。
	finish := func() error {
		mu.Lock()
		frames := slices.Collect(maps.Keys(moved))
		mu.Unlock()
		if u := s.takeBlockedFrame(frames); u != "" {
			return s.explain(fmt.Errorf("許可していないオリジンへのページ移動を止めました: %s", u))
		}
		return s.explain(nil)
	}
	// 下調べで見つけた要素(ノード)を働きかけに使えるよう、一続きの操作にする。
	steps := []chromedp.Action[chromedp.Void]{chromedp.Func(func(context.Context, *chromedp.Target) error { sending(); return nil }), send}
	if find != nil {
		steps = append([]chromedp.Action[chromedp.Void]{find}, steps...)
	}
	if err := s.do(ctx, steps...); err != nil {
		return s.explain(err)
	}
	settled := func() (start, done bool) {
		mu.Lock()
		defer mu.Unlock()
		return started, started && len(requested) == 0 && len(loading) == 0
	}
	grace := time.After(navigationGrace)
	var noLoad <-chan time.Time
	timeout := time.After(opTimeout)
	for {
		start, done := settled()
		if done {
			return finish()
		}
		select {
		case <-changed:
		case <-grace:
			if !start {
				return finish()
			}
			// 移動を頼んでも読み込みが始まらないもの(mailto: など、ブラウザの外で開くもの)は、少し待って終える。
			noLoad = time.After(2 * time.Second)
		case <-noLoad:
			mu.Lock()
			clear(requested)
			mu.Unlock()
		case <-timeout:
			// 働きかけはページに届いているので、要素が見つからないのではなく、読み込みが終わらない。
			return s.explain(fmt.Errorf("働きかけたあと、ページの読み込みが %s たっても終わりませんでした", opTimeout))
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func runValue[T any](ctx context.Context, s *session, a chromedp.Action[T]) (T, error) {
	if err := s.takeTrouble(); err != nil {
		var zero T
		return zero, err
	}
	tctx, cancel := s.opContext(ctx)
	defer cancel()
	v, err := chromedp.Run(tctx, a)
	return v, s.explain(err)
}

// fail は、操作の外(見張りやダイアログへの答え)で起きたエラーを、次の操作のエラーとして返すために残す。
// ブラウザを閉じたことによるエラーは残さない。
func (s *session) fail(msg string, err error) {
	if err == nil || s.ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	if s.trouble == nil {
		s.trouble = fmt.Errorf("%s: %w", msg, err)
	}
	s.mu.Unlock()
}

// takeTrouble は fail で残したエラーを返して忘れる。
func (s *session) takeTrouble() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.trouble
	s.trouble = nil
	return err
}

func (s *session) explain(err error) error {
	if trouble := s.takeTrouble(); trouble != nil {
		return trouble
	}
	if b := s.takeBlocked(); b != "" {
		return errors.New(b)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s 待っても終わりませんでした(要素が見つからない可能性があります)", opTimeout)
	}
	return err
}

// origin は今のページのオリジン。
func (s *session) origin(ctx context.Context) (string, error) {
	loc, err := runValue(ctx, s, chromedp.Location())
	if err != nil {
		return "", err
	}
	return scenario.OriginOf(loc)
}

func (s *session) Close() error {
	s.cancel()
	s.allocCancel()
	return errors.Join(os.RemoveAll(s.profile), os.RemoveAll(s.downloads))
}

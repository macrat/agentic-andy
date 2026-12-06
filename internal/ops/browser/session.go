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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/chromedp/cdproto/browser"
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
	blocked string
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
		home, _ := os.UserHomeDir()
		for _, base := range []string{"/Applications", filepath.Join(home, "Applications")} {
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
		os.RemoveAll(profile)
		return nil, err
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:], chromedp.ExecPath(path), chromedp.UserDataDir(profile),
		// 戻るでキャッシュからページを出すと読み込みが起きず、browser.back が読み込みを待ち続ける。
		chromedp.Flag("disable-features", "Translate,BlinkGenPropertyTrees,BackForwardCache"))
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
		s.Close()
		return nil, fmt.Errorf("ブラウザを起動できません: %w", err)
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
	_, err := chromedp.CallBrowser(s.ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior: browser.SetDownloadBehaviorBehaviorAllowAndName, DownloadPath: s.downloads, EventsEnabled: new(true)})
	return err
}

// guard は、許したオリジンの外へのページ移動を止める。
func (s *session) guard(paused iter.Seq2[fetch.EventRequestPaused, error]) {
	for ev, err := range paused {
		if err != nil {
			return
		}
		origin, oerr := scenario.OriginOf(ev.Request.URL)
		s.mu.Lock()
		ok := oerr == nil && matchAny(s.allowed, origin)
		if !ok {
			s.blocked = ev.Request.URL
		}
		s.mu.Unlock()
		if ok {
			_, _ = chromedp.Call(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
		} else {
			_, _ = chromedp.Call(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
		}
	}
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
	s.blocked = ""
}

// takeBlocked は、止めたページ移動があればその URL を返して忘れる。
func (s *session) takeBlocked() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.blocked
	s.blocked = ""
	return b
}

// run は操作の呼び出しの文脈で、時間の上限を付けてブラウザの操作をする。
func (s *session) run(ctx context.Context, steps ...chromedp.Action[chromedp.Void]) error {
	tctx, cancel := context.WithTimeout(s.ctx, opTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	err := chromedp.Do(tctx, steps...)
	return s.explain(err)
}

// navigationGrace は、クリックのあとにページの読み込みが始まるのを待つ時間。
const navigationGrace = 300 * time.Millisecond

// runSettled は操作をして done を呼び、それでページの読み込みが始まったら、読み込みが終わるまで待つ。
// フォームの送信やリンクのクリックのあと、次の手順が前のページを読まないようにする。
func (s *session) runSettled(ctx context.Context, step chromedp.Action[chromedp.Void], done func()) error {
	lctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	var mu sync.Mutex
	loading := map[string]bool{}
	started, requested := false, false
	changed := make(chan struct{}, 1)
	if err := chromedp.Listen(lctx, func(ev any) {
		mu.Lock()
		defer mu.Unlock()
		switch ev := ev.(type) {
		case *page.EventFrameRequestedNavigation:
			started, requested = true, true
		case *page.EventFrameStartedLoading:
			started, requested, loading[string(ev.FrameID)] = true, false, true
		case *page.EventFrameStoppedLoading:
			delete(loading, string(ev.FrameID))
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
	if err := s.run(ctx, step); err != nil {
		return err
	}
	done()
	settled := func() (bool, bool) {
		mu.Lock()
		defer mu.Unlock()
		return started, started && !requested && len(loading) == 0
	}
	grace := time.After(navigationGrace)
	timeout := time.After(opTimeout)
	for {
		start, done := settled()
		if done {
			return s.explain(nil)
		}
		select {
		case <-changed:
		case <-grace:
			if !start {
				return nil
			}
		case <-timeout:
			return s.explain(context.DeadlineExceeded)
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func runValue[T any](ctx context.Context, s *session, a chromedp.Action[T]) (T, error) {
	tctx, cancel := context.WithTimeout(s.ctx, opTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()
	v, err := chromedp.Run(tctx, a)
	return v, s.explain(err)
}

func (s *session) explain(err error) error {
	if b := s.takeBlocked(); b != "" {
		return fmt.Errorf("許可していないオリジンへのページ移動を止めました: %s", b)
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

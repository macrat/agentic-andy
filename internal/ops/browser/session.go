package browser

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/origin"
)

// waitTimeout は、要素が操作できるようになるまでと、クリックでダウンロードが始まるまでを待つ長さ。
// loadTimeout は、ページを読み込み終えるまで待つ長さ。
var waitTimeout, loadTimeout = 30 * time.Second, 30 * time.Second

// ErrLaunch は、ブラウザを起動できないこと。
var ErrLaunch = errors.New("ブラウザを起動できません")

// poll は、操作できるかを確かめ直す間隔。
const poll = 50 * time.Millisecond

//go:embed page.js
var pageJS string

type settings struct {
	Executable string `json:"executable"`
	Show       bool   `json:"show"`
}

var settingsSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"properties": map[string]any{
		"executable": map[string]any{"type": "string", "minLength": 1,
			"description": "ブラウザの実行ファイル。省くと Chrome、なければ Edge を OS の決まった場所から探す"},
		"show": map[string]any{"type": "boolean", "description": "true ならブラウザの画面を出す。省くと出さない"},
	},
}

// saved は、再開したときに開き直すための状態。
type saved struct {
	URL     string                 `json:"url"`
	Cookies []*network.CookieParam `json:"cookies"`
}

// session は 1 回の実行が使うブラウザと、その 1 つのタブ。
type session struct {
	ctx     context.Context // タブの chromedp のコンテキスト
	cancel  context.CancelFunc
	frame   cdp.FrameID // タブのいちばん外のフレーム
	state   string      // saved を書くファイル
	dl      string      // ダウンロードを一時的に置くフォルダ
	origins []string

	mu sync.Mutex // 操作を 1 つずつにする

	loading atomic.Bool // タブがページを読み込んでいる

	world runtime.ExecutionContextID // page.js を置いた分離された世界。0 ならまだない
	name  string                     // 分離された世界で page.js の関数を置く、推測できない名前
	saved []byte                     // 最後に state に書いた内容

	last    string // 最後に開いていた、ログインのページではないページの URL
	back    string // ログインし直したあとに戻るページの URL
	checked bool   // 前の操作の後で、ログインのページが出ていないことを確かめた

	blockedMu sync.Mutex
	blocked   []string // origins の外なので止めたページ遷移の URL
}

func use(ctx context.Context, env *op.Env) (*session, error) {
	return op.Session(ctx, env, "browser", func(ctx context.Context) (*session, error) { return launch(ctx, env) })
}

// launch はブラウザを起動し、前に保存した状態があればそこから開き直す。
func launch(ctx context.Context, env *op.Env) (*session, error) {
	set, err := op.Settings[settings](env, "browser")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(env.StateDir, "browser")
	s := &session{name: "andy_" + rand.Text(), state: filepath.Join(dir, "state.json"), dl: filepath.Join(dir, "downloads"), origins: env.Origins}
	if err := os.MkdirAll(s.dl, 0o700); err != nil {
		return nil, err
	}
	// Cookie 以外のストレージ(localStorage など)はプロファイルに残し、再開したときに読み直させる。
	opts := []chromedp.ExecAllocatorOption{chromedp.UserDataDir(filepath.Join(dir, "profile"))}
	if set.Executable != "" {
		opts = append(opts, chromedp.ExecPath(set.Executable))
	}
	if v := utf8Locale(); v != "" {
		opts = append(opts, chromedp.Env(v))
	}
	if os.Geteuid() == 0 {
		// Chrome は root ではサンドボックスを使えず、外さないと起動しない。
		opts = append(opts, chromedp.NoSandbox)
	}
	ctxOpts := []chromedp.ContextOption{chromedp.WithAllocatorOptions(opts...)}
	if set.Show {
		ctxOpts = append(ctxOpts, chromedp.WithVisibleWindow())
	}
	// ブラウザは実行の終わりまで使うので、操作のコンテキストではなく Close で閉じる。
	s.ctx, s.cancel = chromedp.NewContext(context.Background(), ctxOpts...)
	stop := context.AfterFunc(ctx, s.cancel)
	err = s.start()
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		s.Close()
		return nil, fmt.Errorf("%w: %w", ErrLaunch, err)
	}
	return s, nil
}

func (s *session) start() error {
	if err := chromedp.Do(s.ctx); err != nil {
		return err
	}
	// ページ遷移はポップアップのものも含めてブラウザ全体で送る前に止め、origins の中だけを通す。
	paused := chromedp.BrowserEvents(s.ctx, fetch.RequestPaused)
	if _, err := chromedp.CallBrowser(s.ctx, fetch.Enable, fetch.EnableParams{
		Patterns: []*fetch.RequestPattern{{ResourceType: network.ResourceTypeDocument}},
	}); err != nil {
		return err
	}
	go s.guard(paused)
	if _, err := chromedp.CallBrowser(s.ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior: browser.SetDownloadBehaviorBehaviorAllowAndName, DownloadPath: s.dl, EventsEnabled: new(true),
	}); err != nil {
		return err
	}
	tree, err := chromedp.Call(s.ctx, page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return err
	}
	s.frame = tree.FrameTree.Frame.ID
	if err := chromedp.Listen(s.ctx, s.track); err != nil {
		return err
	}

	data, err := os.ReadFile(s.state)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var st saved
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("保存したブラウザの状態が読めません: %w", err)
	}
	if len(st.Cookies) > 0 {
		if _, err := chromedp.CallBrowser(s.ctx, storage.SetCookies, storage.SetCookiesParams{Cookies: st.Cookies}); err != nil {
			return err
		}
	}
	if st.URL == "about:blank" {
		return nil // まだ何も開いていなかった
	}
	err = s.do(s.ctx, func(ctx context.Context) error { return s.navigate(ctx, st.URL) })
	s.last = st.URL // セッションが切れてログインのページに移されていても、戻る先は前に開いていたページ
	return err
}

func (s *session) guard(paused iter.Seq2[fetch.EventRequestPaused, error]) {
	for ev, err := range paused {
		if err != nil {
			return
		}
		if s.allowed(ev.Request.URL) {
			chromedp.CallBrowser(s.ctx, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
			continue
		}
		s.blockedMu.Lock()
		s.blocked = append(s.blocked, ev.Request.URL)
		s.blockedMu.Unlock()
		chromedp.CallBrowser(s.ctx, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonBlockedByClient})
	}
}

// Close はブラウザを閉じる。
func (s *session) Close() error {
	err := chromedp.Cancel(s.ctx)
	s.cancel()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// tab は、ctx が切れると切れるタブのコンテキストを返す。終わったら cancel を呼ぶ。
func (s *session) tab(ctx context.Context) (tab context.Context, cancel func()) {
	tab, cancelTab := context.WithCancel(s.ctx)
	stop := context.AfterFunc(ctx, cancelTab)
	return tab, func() {
		stop()
		cancelTab()
	}
}

// do は操作を 1 つずつ動かし、終わったら開いている URL と Cookie を保存する。
// 操作の途中で origins の外へ移ろうとしたら、操作が終わっていてもエラーにする。
// ログインのページの見分け方(op.WithLogin)を伝えられていたら、操作の前後にログインのページが出ていないかを確かめ、
// 出ていれば戻る先を覚えて op.ErrLoginRequired を返す。ログインし直したあとの操作は、その戻る先を開いてから動かす。
func (s *session) do(ctx context.Context, f func(ctx context.Context) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tab, cancel := s.tab(ctx)
	defer cancel()
	login, watch := op.LoginOf(ctx)
	watch = watch && !login.Active
	checked := s.checked
	s.checked = false
	err := s.settle(tab)
	if err == nil && watch && s.back != "" {
		err = s.navigate(tab, s.back)
		s.back = ""
	}
	// 前の操作の後で確かめていれば、ページは変わっていない
	if err == nil && watch && !checked {
		err = s.checkLogin(tab, login.When)
	}
	if err == nil {
		err = f(tab)
	}
	if err == nil && watch {
		err = s.checkLogin(tab, login.When)
		s.checked = err == nil
	}
	s.blockedMu.Lock()
	blocked := s.blocked
	s.blocked = nil
	s.blockedMu.Unlock()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case len(blocked) > 0:
		return fmt.Errorf("origins の外へは移れません: %s", strings.Join(blocked, ", "))
	case err != nil:
		return err
	}
	return s.save(tab, login)
}

// checkLogin は、ログインのページが出ていたら、ログインし直したあとに前のページへ戻るようにして op.ErrLoginRequired を返す。
func (s *session) checkLogin(ctx context.Context, when string) error {
	on, err := s.onLoginPage(ctx, when)
	if err != nil || !on {
		return err
	}
	s.back = s.last
	return op.ErrLoginRequired
}

// onLoginPage は、ログインのページにだけある要素 when があるかを返す。
func (s *session) onLoginPage(ctx context.Context, when string) (bool, error) {
	r, err := eval(ctx, s, "read", when, nil, nil)
	return len(r.Values) > 0, err
}

// save は開いている URL と Cookie を保存する。ログインし直している最中にログインのページを開いていたら、
// URL はその前のページのままにする。再開したときに開き直すのはログインのページではない。
func (s *session) save(ctx context.Context, login op.Login) error {
	u, err := chromedp.Run(ctx, chromedp.Location())
	if err != nil {
		return err
	}
	onLogin := false
	if login.Active {
		if onLogin, err = s.onLoginPage(ctx, login.When); err != nil {
			return err
		}
	}
	if !onLogin {
		s.last = u
	}
	res, err := chromedp.CallBrowser(ctx, storage.GetCookies, storage.GetCookiesParams{})
	if err != nil {
		return err
	}
	st := saved{URL: s.last, Cookies: []*network.CookieParam{}}
	for _, c := range res.Cookies {
		if c.PartitionKeyOpaque {
			continue // 設定し直せない
		}
		p := &network.CookieParam{
			Name: c.Name, Value: c.Value, Domain: c.Domain, Path: c.Path, Secure: c.Secure, HTTPOnly: c.HTTPOnly,
			SameSite: c.SameSite, Priority: c.Priority, SourceScheme: c.SourceScheme, SourcePort: c.SourcePort, PartitionKey: c.PartitionKey,
		}
		if !c.Session {
			p.Expires = cdp.TimeSinceEpoch(c.Expires)
		}
		st.Cookies = append(st.Cookies, p)
	}
	data, err := json.Marshal(st)
	if err != nil || bytes.Equal(data, s.saved) {
		return err
	}
	s.saved = data
	tmp := s.state + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.state)
}

// allowed は u が origins の中かを返す。
func (s *session) allowed(u string) bool {
	o, err := origin.Of(u)
	return err == nil && slices.Contains(s.origins, o)
}

func (s *session) navigate(ctx context.Context, u string) error {
	if !s.allowed(u) {
		return fmt.Errorf("origins の外へは移れません: %s", u)
	}
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	return chromedp.Do(ctx, chromedp.Navigate(u))
}

// eval は、ページのスクリプトからは触れない分離された世界で page.js を動かす。
// 世界はページを移ると消えるので、使えなくなったら作り直す。page.js の関数は推測できない名前で置き、
// 番号が使い回された別の実行コンテキスト(ページ自身のものを含む)では呼べないようにする。
func eval(ctx context.Context, s *session, kind, selector string, value, origin any) (result, error) {
	args, err := json.Marshal([]any{kind, selector, value, origin})
	if err != nil {
		return result{}, err
	}
	cached := s.world != 0
	if !cached {
		w, err := chromedp.Call(ctx, page.CreateIsolatedWorld, page.CreateIsolatedWorldParams{FrameID: s.frame, WorldName: "agentic-andy"})
		if err != nil {
			return result{}, err
		}
		in := func(p *runtime.EvaluateParams) { p.ContextID = w.ExecutionContextID }
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void]("globalThis."+s.name+" = "+pageJS, in)); err != nil {
			return result{}, err
		}
		s.world = w.ExecutionContextID
	}
	in := func(p *runtime.EvaluateParams) { p.ContextID = s.world }
	r, err := chromedp.Run(ctx, chromedp.Evaluate[result](s.name+"(..."+string(args)+")", in))
	switch {
	case err != nil && cached:
		s.world = 0 // ページを移って消えた世界だったので、作り直す
		return eval(ctx, s, kind, selector, value, origin)
	case err != nil:
		return r, err
	case r.Error != "":
		return r, failed(r.Error)
	}
	return r, nil
}

// failed は待っても変わらない誤り。
type failed string

func (f failed) Error() string { return string(f) }

// result は page.js の戻り値。
type result struct {
	Wait   string     `json:"wait"`
	Error  string     `json:"error"`
	Values []any      `json:"values"`
	Rect   [4]float64 `json:"rect"`
	Origin string     `json:"origin"`
}

// wait は selector の要素が kind の操作をできるようになるまで待つ。
// クリックは、要素の位置が続けて 2 回同じだったとき(動いていないとき)に限る。
func wait(ctx context.Context, s *session, kind, selector string) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	var prev *result // 前に確かめたときの結果
	reason := ""     // 操作できない理由。待ち切って評価が止められたときは、その前の理由のままにする
	for {
		r, err := eval(ctx, s, kind, selector, nil, nil)
		var f failed
		switch {
		case errors.As(err, &f):
			return r, err
		case err != nil:
			r.Wait = err.Error() // ページを移っている途中など
		}
		got := r
		if kind == "click" && r.Wait == "" && (prev == nil || prev.Wait != "" || prev.Rect != r.Rect) {
			r.Wait = "動いています"
		}
		if r.Wait == "" {
			return r, nil
		}
		if ctx.Err() == nil || reason == "" {
			reason = r.Wait
		}
		prev = &got
		select {
		case <-ctx.Done():
			return r, fmt.Errorf("%s を操作できません: %s: %w", selector, reason, ctx.Err())
		case <-time.After(poll):
		}
	}
}

// fill は selector の欄に value を入力する。秘密情報は、入力する欄があるページのオリジンで引く。
func (s *session) fill(ctx context.Context, c *op.Call, selector string, value any) error {
	for {
		r, err := wait(ctx, s, "fill", selector)
		if err != nil {
			return err
		}
		text, err := c.Env.Reveal(ctx, value, r.Origin)
		if err != nil {
			return err
		}
		r, err = eval(ctx, s, "fill", selector, text, r.Origin)
		if err != nil || r.Wait == "" {
			return err
		}
	}
}

// track はタブの読み込みの様子を追う。Chrome の中で動くので、すぐに返る。
func (s *session) track(ev any) {
	switch ev := ev.(type) {
	case *page.EventFrameRequestedNavigation:
		if ev.FrameID == s.frame && ev.Disposition == page.ClientNavigationDispositionCurrentTab {
			s.loading.Store(true)
		}
	case *page.EventFrameStartedLoading:
		if ev.FrameID == s.frame {
			s.loading.Store(true)
		}
	case *page.EventFrameStoppedLoading:
		if ev.FrameID == s.frame {
			s.loading.Store(false)
		}
	}
}

// settle は、タブが読み込み中でなくなるまで待つ。
func (s *session) settle(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, loadTimeout)
	defer cancel()
	for s.loading.Load() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("ページを読み込み終わりません: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
	return nil
}

// click は selector の要素をクリックする。クリックでページを移るなら、読み込み終わるまで待つ。
func (s *session) click(ctx context.Context, selector string) error {
	r, err := wait(ctx, s, "click", selector)
	if err != nil {
		return err
	}
	x, y := r.Rect[0]+r.Rect[2]/2, r.Rect[1]+r.Rect[3]/2
	if err := chromedp.Do(ctx, chromedp.MouseEvent(chromedp.MouseMoved, x, y), chromedp.MouseClickXY(x, y)); err != nil {
		return err
	}
	// ポップアップが開いても、このタブを前に出したままにする。後ろのタブはタイマーが遅れ、画面も描かれない。
	if _, err := chromedp.Call(ctx, page.BringToFront, cdp.Empty{}); err != nil {
		return err
	}
	// フォームの送信のように、クリックの後のタスクで始まるページ遷移もあるので、ページのタスクを一巡りさせてから待つ。
	// ページを移り始めて実行コンテキストが消えたときのエラーは気にしない。
	chromedp.Run(ctx, chromedp.Evaluate[chromedp.Void]("new Promise((r) => setTimeout(r))", chromedp.EvalAwaitPromise))
	return s.settle(ctx)
}

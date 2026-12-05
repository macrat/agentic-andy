package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

// sessionSite は、ログインでセッションを発行し、expire で今あるセッションをすべて切るサイト。
// セッションがなければ /login へ移す。/detail/1 の送信は数える。
type sessionSite struct {
	*httptest.Server
	mu       sync.Mutex
	sessions map[string]bool
	logins   atomic.Int32
	sent     atomic.Int32
	// expireOnSend なら、次の送信の前にセッションを切る。
	expireOnSend atomic.Bool
}

func newSessionSite(t *testing.T) *sessionSite {
	site := &sessionSite{sessions: map[string]bool{}}
	site.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := func(body string) {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<!doctype html><title>t</title><body>%s</body>", body)
		}
		switch r.URL.Path {
		case "/login":
			page(`<form method="post" action="/session"><input name="pw" type="password"><button id="go">login</button></form>`)
			return
		case "/session":
			r.ParseForm()
			if r.Form.Get("pw") != "secret-pw" {
				http.Error(w, "wrong", http.StatusForbidden)
				return
			}
			id := fmt.Sprint(site.logins.Add(1))
			site.mu.Lock()
			site.sessions[id] = true
			site.mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: id, Path: "/"})
			http.Redirect(w, r, "/home", http.StatusSeeOther)
			return
		}
		if r.URL.Path == "/send" && site.expireOnSend.CompareAndSwap(true, false) {
			site.expire()
		}
		c, err := r.Cookie("sid")
		site.mu.Lock()
		valid := err == nil && site.sessions[c.Value]
		site.mu.Unlock()
		if !valid {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		switch r.URL.Path {
		case "/home":
			page(`<p>ようこそ</p>`)
		case "/list":
			page(`<a href="/detail/1">案件 1</a>`)
		case "/detail/1":
			page(`<h1 id="title">案件 1</h1><form method="post" action="/send"><button id="send">送る</button></form>`)
		case "/send":
			site.sent.Add(1)
			page(`<p id="done">送りました</p>`)
		}
	}))
	t.Cleanup(site.Close)
	return site
}

func (site *sessionSite) expire() {
	site.mu.Lock()
	clear(site.sessions)
	site.mu.Unlock()
}

// task は、最初のログインも login の関数に任せ、一覧から詳細を開いて数日待ち、見出しを読んで送信するタスク。
func (site *sessionSite) task() string {
	return fmt.Sprintf(`{"scenario":{"origins":[%[1]q],
		"login":{"when":"[name=pw]","call":"login"},
		"functions":{"login":{"steps":[
			{"id":"open","op":"browser.open","args":{"url":"%[1]s/login"}},
			{"id":"submit","op":"browser.click","args":{"selector":"#go","navigate":true,"fill":[{"selector":"[name=pw]","value":{"$secret":"pw"}}]}}
		]}},
		"steps":[
			{"id":"list","op":"browser.open","args":{"url":"%[1]s/list"}},
			{"id":"detail","op":"browser.click","args":{"selector":"a","navigate":true}},
			{"id":"pause","wait":"P3D"},
			{"id":"title","op":"browser.read","args":{"selector":"#title"}},
			{"id":"send","op":"browser.click","args":{"selector":"#send"}},
			{"id":"done","op":"browser.read","args":{"selector":"#done"}}
		],
		"output":{"title":{"$ref":"title"},"done":{"$ref":"done"}}}}`, site.URL)
}

// セッションが切れてログインのページへ移されたら、ログインだけやり直し、元のページに戻って続ける。
// 最初のログイン、数日待って再開したとき(開き直したページがログインのページだった)、送信で切れていたときの 3 回。
func TestReloginWhenSessionExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	site := newSessionSite(t)
	keys := &secrets.Memory{}
	keys.Set(ctx, site.URL, "pw", "secret-pw")
	dir, tmp := t.TempDir(), t.TempDir()
	waiting := make(chan struct{}, 1)
	open := func(sleep func(context.Context, time.Time) error) *Service {
		s, err := Open(Options{Dir: dir, TempDir: tmp, Secrets: keys, Families: []op.Family{browser.Family}, Sleep: sleep,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(func(ctx context.Context, _ time.Time) error {
		waiting <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	approve(t, s, "reply", site.task())
	id := start(t, s, "reply")
	select {
	case <-waiting:
	case <-time.After(30 * time.Second):
		r, _ := s.Run(ctx, id)
		t.Fatalf("待つステップまで進みません: %+v", r)
	}
	if n := site.logins.Load(); n != 1 {
		t.Fatalf("待つまでのログイン = %d 回", n)
	}
	s.Close()

	// 待っている間にセッションが切れ、送信の前にもう一度切れる
	site.expire()
	site.expireOnSend.Store(true)
	s = open(func(context.Context, time.Time) error { return nil })
	t.Cleanup(func() { s.Close() })
	r := waitState(t, s, id, store.Done)
	if string(r.Output) != `{"done":"送りました","title":"案件 1"}` {
		t.Errorf("output = %s, error = %s", r.Output, r.Error)
	}
	if n := site.logins.Load(); n != 3 {
		t.Errorf("ログイン = %d 回、3 回のはず", n)
	}
	if n := site.sent.Load(); n != 1 {
		t.Errorf("送信 = %d 回", n)
	}
}

// ログインし直してもログインのページが出るなら、繰り返さずにそのステップを失敗にする。
func TestReloginFailsWhenLoginDoesNotHelp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	site := newSessionSite(t)
	keys := &secrets.Memory{}
	keys.Set(ctx, site.URL, "pw", "wrong-pw")
	s, err := Open(Options{Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: keys, Families: []op.Family{browser.Family},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	task := fmt.Sprintf(`{"scenario":{"origins":[%[1]q],
		"login":{"when":"[name=pw]","call":"login"},
		"functions":{"login":{"steps":[
			{"id":"open","op":"browser.open","args":{"url":"%[1]s/login"}},
			{"id":"submit","op":"browser.click","args":{"selector":"#go","navigate":true,"fill":[{"selector":"[name=pw]","value":{"$secret":"pw"}}]}}
		]}},
		"steps":[{"id":"list","op":"browser.open","args":{"url":"%[1]s/list"}}]}}`, site.URL)
	approve(t, s, "reply", task)
	r := waitState(t, s, start(t, s, "reply"), store.Failed)
	var e RunError
	if err := json.Unmarshal(r.Error, &e); err != nil || e.Path != "/steps/0" || !strings.Contains(e.Message, "ログイン") {
		t.Errorf("error = %s", r.Error)
	}
}

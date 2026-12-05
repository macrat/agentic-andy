package service

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/secrets"
)

// 下書きにせずに動かして、ログインした先のページを読ませる。ログインは通し、送信のボタンは押さず、実行は残さない。
func TestProbeShowsPageAfterLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := func(body string) {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<!doctype html><title>t</title><body>%s</body>", body)
		}
		switch r.URL.Path {
		case "/login":
			page(`<form method="post" action="/session"><input name="pw" type="password"><button id="go">login</button></form>`)
		case "/session":
			r.ParseForm()
			if r.Form.Get("pw") != "secret-pw" {
				http.Error(w, "wrong", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			http.Redirect(w, r, "/list", http.StatusSeeOther)
		case "/list":
			if c, err := r.Cookie("sid"); err != nil || c.Value != "ok" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			page(`<table id="results"><tr class="row"><td><a href="/detail/1">案件 1</a></td></tr></table>
				<form method="post" action="/send"><textarea name="msg"></textarea><button id="send">送る</button></form>`)
		case "/send":
			sent.Add(1)
			page("sent")
		}
	}))
	t.Cleanup(srv.Close)
	keys := &secrets.Memory{}
	keys.Set(ctx, srv.URL, "pw", "secret-pw")
	s, err := Open(Options{Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: keys, Families: []op.Family{browser.Family},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	task := fmt.Sprintf(`{"scenario":{"origins":[%q],"steps":[
		{"id":"open","op":"browser.open","args":{"url":%q}},
		{"id":"login","op":"browser.click","args":{"selector":"#go","navigate":true,"fill":[{"selector":"[name=pw]","value":{"$secret":"pw"}}]}},
		{"id":"send","op":"browser.click","args":{"selector":"#send","fill":[{"selector":"[name=msg]","value":"こんにちは"}]}}
	]}}`, srv.URL, srv.URL+"/login")
	res, err := s.Probe(ctx, "jobs", []byte(task), nil)
	if err != nil {
		t.Fatal(err)
	}
	page := res.Pages["browser"]
	for _, want := range []string{"URL: " + srv.URL + "/list", `<table id="results">`, `<button id="send">`} {
		if !strings.Contains(page, want) {
			t.Errorf("ページに %q がありません:\n%s", want, page)
		}
	}
	if strings.Contains(page, "secret-pw") {
		t.Error("秘密情報がページの様子に入っています")
	}
	if res.Error != nil {
		t.Errorf("エラー = %+v", res.Error)
	}
	if n := sent.Load(); n != 0 {
		t.Errorf("送信のボタンを押しました(%d 回)", n)
	}
	if runs, err := s.Runs(ctx, ""); err != nil || len(runs) != 0 {
		t.Errorf("実行が残っています: %+v, %v", runs, err)
	}
	if tasks, _ := s.Tasks(ctx); len(tasks) != 0 {
		t.Errorf("下書きが残っています: %+v", tasks)
	}

	// 止まったときも、止まったところのページと理由を返す
	broken := fmt.Sprintf(`{"scenario":{"origins":[%q],"steps":[
		{"id":"open","op":"browser.open","args":{"url":%q}},
		{"id":"nothing","op":"browser.read","args":{"selector":"a["}}
	]}}`, srv.URL, srv.URL+"/login")
	res, err = s.Probe(ctx, "jobs", []byte(broken), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Error == nil || res.Error.Path != "/steps/1" || !strings.Contains(res.Pages["browser"], "/login") {
		t.Errorf("止まったときの結果 = %+v", res)
	}
	if _, err := s.Probe(ctx, "jobs", []byte(`{"scenario":{}}`), nil); err == nil {
		t.Error("誤ったタスクを動かしました")
	}
	if runs, _ := s.Runs(ctx, ""); len(runs) != 0 {
		t.Errorf("実行が残っています: %+v", runs)
	}
}

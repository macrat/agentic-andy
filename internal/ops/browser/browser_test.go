package browser_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

func site(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>t</title></head><body>%s</body></html>", body)
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form method="post" action="/login"><input id="user" name="user"><input id="pass" name="pass" type="password"><button id="go">go</button></form>`)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("user") != "alice" || r.FormValue("pass") != "s3cret" {
			http.Error(w, "bad login", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
		http.Redirect(w, r, "/search", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /search", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("sid"); err != nil || c.Value != "ok" {
			http.Error(w, "login first", http.StatusForbidden)
			return
		}
		page(w, `<div id="results"><a class="item" href="/detail/1">1</a><a class="item" href="/detail/2">2</a></div><a id="evil" href="http://evil.invalid/">x</a>`)
	})
	mux.HandleFunc("GET /detail/{n}", func(w http.ResponseWriter, r *http.Request) {
		page(w, fmt.Sprintf(`<h1>案件 %s</h1><a id="pdf" href="/file/%s.pdf">pdf</a>`, r.PathValue("n"), r.PathValue("n")))
	})
	mux.HandleFunc("GET /file/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", "attachment; filename="+r.PathValue("name"))
		fmt.Fprint(w, "%PDF-1.4 "+r.PathValue("name"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func needBrowser(t *testing.T) {
	if _, err := browser.FindBrowser(); err != nil {
		t.Skip(err)
	}
}

func catalog() engine.Catalog { return engine.Catalog{}.Add(core.Ops()...).Add(browser.Ops()...) }

func TestLoginSearchDownload(t *testing.T) {
	needBrowser(t)
	srv := site(t)
	svc := testutil.NewServices()
	svc.Secrets[srv.URL+" password"] = "s3cret"
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/login"}},
		{"id": "user", "op": "browser.type", "args": {"selector": "#user", "text": "alice"}},
		{"id": "pass", "op": "browser.type", "args": {"selector": "#pass", "secret": {"origin": "%[1]s", "name": "password"}}},
		{"id": "go", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "wait", "op": "browser.wait", "args": {"selector": "#results"}},
		{"id": "links", "op": "browser.links", "args": {"selector": "#results a.item"}, "as": "urls"},
		{"id": "init", "set": {"found": "[]"}},
		{"id": "each", "for": "u", "in": "$urls", "do": [
			{"id": "detail", "op": "browser.open", "args": {"origins": ["%[1]s"]}, "with": {"url": "$u"}},
			{"id": "title", "op": "browser.text", "args": {"selector": "h1"}, "as": "h"},
			{"id": "dl", "op": "browser.download", "args": {"selector": "#pdf"}, "as": "file"},
			{"id": "read", "op": "file.read", "with": {"path": "$file"}, "as": "body"},
			{"id": "add", "set": {"found": "$found + [{title: $h, file: $file, body: $body}]"}}
		]}
	], "output": "$found"}`, srv.URL))

	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if !r.OK() {
		t.Fatal(r.Err())
	}
	if !reflect.DeepEqual(r.Secrets, []scenario.SecretUse{{Origin: srv.URL, Name: "password"}}) {
		t.Fatalf("秘密情報の洗い出し: %+v", r.Secrets)
	}
	if len(r.Sends) != 1 || r.Sends[0].Dest != srv.URL {
		t.Fatalf("送り先の洗い出し: %+v", r.Sends)
	}

	out, j := testutil.Run(t, s, catalog(), svc)
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	want := []any{
		map[string]any{"title": "案件 1", "file": "downloads/1.pdf", "body": "%PDF-1.4 1.pdf"},
		map[string]any{"title": "案件 2", "file": "downloads/2.pdf", "body": "%PDF-1.4 2.pdf"},
	}
	if !reflect.DeepEqual(out.Output, want) {
		t.Fatalf("got %#v", out.Output)
	}
	for _, e := range j.Events {
		if strings.Contains(fmt.Sprint(e), "s3cret") {
			t.Fatalf("記録に秘密情報の値が出ています: %+v", e)
		}
	}
}

func TestNavigationOutsideOriginsIsBlocked(t *testing.T) {
	needBrowser(t)
	srv := site(t)
	svc := testutil.NewServices()
	svc.Secrets[srv.URL+" password"] = "s3cret"
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/login"}},
		{"id": "user", "op": "browser.type", "args": {"selector": "#user", "text": "alice"}},
		{"id": "pass", "op": "browser.type", "args": {"selector": "#pass", "secret": {"origin": "%[1]s", "name": "password"}}},
		{"id": "go", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "wait", "op": "browser.wait", "args": {"selector": "#evil"}},
		{"id": "evil", "op": "browser.click", "args": {"selector": "#evil"}},
		{"id": "after", "op": "browser.url"}
	]}`, srv.URL))
	out, _ := testutil.Run(t, s, catalog(), svc)
	if out.Status != engine.Failed || !strings.Contains(out.Error, "evil.invalid") {
		t.Fatalf("%+v", out)
	}
}

func TestSecretOnlyForItsOrigin(t *testing.T) {
	s := testutil.Parse(t, `{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "https://a.example.com/"}},
		{"id": "pass", "op": "browser.type", "args": {"selector": "#p", "secret": {"origin": "https://b.example.com", "name": "pw"}}}
	]}`)
	r := scenario.Check(s, catalog(), scenario.CheckOptions{})
	if r.OK() || !strings.Contains(r.Err().Error(), "b.example.com") {
		t.Fatalf("%v", r.Err())
	}
}

func TestDynamicURLNeedsOrigins(t *testing.T) {
	s := testutil.Parse(t, `{"steps": [{"id": "open", "op": "browser.open", "with": {"url": "\"https://x.example.com\""}}]}`)
	if r := scenario.Check(s, catalog(), scenario.CheckOptions{}); r.OK() {
		t.Fatal("origins なしで式の url を受け付けました")
	}
}

func TestUploadRejectsSymlinkOutside(t *testing.T) {
	needBrowser(t)
	srv := site(t)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/login"}},
		{"id": "up", "op": "browser.upload", "args": {"selector": "#user", "path": "link"}}
	]}`, srv.URL))
	m, _ := testutil.Machine(t, s, catalog(), testutil.NewServices())
	outside := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(outside, []byte("x"), 0o600)
	if err := os.Symlink(outside, filepath.Join(m.Env.WorkDir, "link")); err != nil {
		t.Skip(err)
	}
	out := m.Run(t.Context())
	if out.Status != engine.Failed || !strings.Contains(out.Error, "外") {
		t.Fatalf("%+v", out)
	}
}

// browser.html は、構造を調べるのに要らない script・style・svg の中身とコメントを除いた HTML を返し、長すぎる部分は省いたことを書く。
func TestHTML(t *testing.T) {
	needBrowser(t)
	long := strings.Repeat("あ", 60000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><body><ul id="list"><li class="row"><a href="/1">一</a></li><!-- メモ --></ul>`+
			`<script>var secret = 1;</script><style>.row{}</style><svg><path d="M0"/></svg><p id="long">%s</p></body></html>`, long)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "list", "op": "browser.html", "args": {"selector": "#list"}, "as": "list"},
		{"id": "body", "op": "browser.html", "args": {"selector": "body"}, "as": "body"}
	], "output": "{list: $list, body: $body}"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	got := out.Output.(map[string]any)
	if got["list"] != `<ul id="list"><li class="row"><a href="/1">一</a></li></ul>` {
		t.Errorf("list: %q", got["list"])
	}
	body := got["body"].(string)
	if strings.Contains(body, "secret") || strings.Contains(body, ".row{}") || strings.Contains(body, "M0") {
		t.Errorf("script・style・svg の中身が残っています: %.300q", body)
	}
	if !strings.HasSuffix(body, "文字を省きました)") || len([]rune(body)) > 50100 {
		t.Errorf("長い HTML を省いていません: 長さ %d、末尾 %q", len([]rune(body)), string([]rune(body)[len([]rune(body))-30:]))
	}
}

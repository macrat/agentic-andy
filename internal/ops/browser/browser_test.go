package browser

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
)

func TestMain(m *testing.M) {
	waitTimeout = 2 * time.Second
	os.Exit(m.Run())
}

// site はログインすると Cookie が付き、Cookie がなければ一覧と PDF を見せないサイト。
// outside は origins の外のサイト(同じサーバーを別のホスト名で指す)の URL。
func site(t *testing.T) (base, outside string, outsideHits *atomic.Int32) {
	outsideHits = &atomic.Int32{}
	var out string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "localhost") {
			outsideHits.Add(1)
			fmt.Fprint(w, "outside")
			return
		}
		html := func(body string) {
			w.Header().Set("content-type", "text/html; charset=utf-8")
			fmt.Fprintf(w, "<!doctype html><title>t</title><body>%s</body>", body)
		}
		switch r.URL.Path {
		case "/storage":
			// 前に開いたときの localStorage の値を出し、次のために書く。
			html(`<h1></h1><script>
				document.querySelector("h1").textContent = localStorage.getItem("k") ?? "none";
				localStorage.setItem("k", "kept");
			</script>`)
			return
		case "/login":
			html(`<form method="post" action="/session">
				<input name="id"><input name="pw" type="password"><button>login</button>
			</form>`)
			return
		case "/disguised":
			// ページのスクリプトがオリジンと DOM の関数を偽っても、入力する側は惑わされない。
			html(fmt.Sprintf(`<input name="pw" type="password"><button>login</button>
				<script>
				Object.defineProperty(window, "origin", { get: () => %q });
				Document.prototype.querySelectorAll = () => [];
				</script>`, out))
			return
		case "/session":
			r.ParseForm()
			if r.Form.Get("id") != "me" || r.Form.Get("pw") != "pw" {
				http.Error(w, "wrong", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "ok", Path: "/"})
			http.Redirect(w, r, "/list", http.StatusSeeOther)
			return
		case "/later":
			// 少し後に現れ、さらに後に有効になるボタンと、覆いが外れるリンク。
			html(`<button id="b" disabled style="display:none" onclick="document.title='clicked'">b</button>
				<a id="a" href="#done">a</a><div id="cover" style="position:fixed;inset:0;background:#fff"></div>
				<script>
				setTimeout(() => b.style.display = "", 300);
				setTimeout(() => b.disabled = false, 600);
				setTimeout(() => cover.remove(), 300);
				</script>`)
			return
		case "/never":
			html(`<button class="dup">1</button><button class="dup">2</button>
				<button id="hidden" style="visibility:hidden">h</button>
				<button id="covered">c</button><div style="position:fixed;inset:0"></div>
				<input id="ro" readonly><select id="sel"><option>x</option></select>`)
			return
		case "/form":
			// 入力欄の値と、input イベントが来た欄を #log に書く。
			html(`<input id="text"><input id="date" type="date"><textarea id="area"></textarea>
				<div id="edit" contenteditable></div><p id="log"></p><p id="events"></p>
				<script>
				addEventListener("input", (e) => {
					events.textContent += e.target.id + " ";
					log.textContent = JSON.stringify([text.value, date.value, area.value, edit.textContent]);
				});
				</script>`)
			return
		case "/links":
			html(fmt.Sprintf(`<a id="out" href="%[1]s/x">out</a>
				<a id="pop" target="_blank" href="%[1]s/pop">pop</a>
				<a id="redirect" href="/redirect">redirect</a>
				<a id="hash" href="#h">hash</a>
				<a id="empty" href="/204">204</a>`, out))
			return
		case "/redirect":
			http.Redirect(w, r, out+"/r", http.StatusFound)
			return
		case "/204":
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if c, err := r.Cookie("sid"); err != nil || c.Value != "ok" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		switch {
		case r.URL.Path == "/list":
			html(`<a class="r" href="/detail/1">one</a> <a class="r" href="/detail/2">two</a>`)
		case strings.HasPrefix(r.URL.Path, "/detail/"):
			html(fmt.Sprintf(`<h1>%s</h1><a class="pdf" href="/doc%s.pdf">pdf</a>`, r.URL.Path, r.URL.Path))
		default:
			w.Header().Set("content-type", "application/pdf")
			w.Header().Set("content-disposition", "attachment; filename=doc.pdf")
			fmt.Fprint(w, "%PDF-1.4 "+r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	out = strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	return srv.URL, out, outsideHits
}

// fill は、セレクタと値を交互に並べたものを、評価した Fill の引数にする。
func fill(pairs ...any) []any {
	var out []any
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, map[string]any{"selector": pairs[i], "value": pairs[i+1]})
	}
	return out
}

type harness struct {
	t   *testing.T
	env *op.Env
}

// newHarness は base を origins にした実行を作る。state を同じにすると、止まった実行を再開したことになる。
func newHarness(t *testing.T, base, workdir, state string, store secrets.Store) *harness {
	root, err := os.OpenRoot(workdir)
	if err != nil {
		t.Fatal(err)
	}
	env := &op.Env{Workdir: root, Origins: []string{base}, Secrets: store, StateDir: state}
	t.Cleanup(func() {
		env.Close()
		root.Close()
	})
	return &harness{t: t, env: env}
}

func (h *harness) call(name string, args map[string]any) (any, error) {
	h.t.Helper()
	for _, s := range Family.Specs {
		if s.Name == name {
			c := &op.Call{Args: args, Env: h.env}
			out, err := s.Run(context.Background(), c)
			if err != nil {
				if os.Getenv("CI") == "" && errors.Is(err, ErrLaunch) {
					h.t.Skip(err)
				}
				return nil, h.env.Redact(err)
			}
			return out, nil
		}
	}
	h.t.Fatalf("no op %s", name)
	return nil, nil
}

func (h *harness) must(name string, args map[string]any) any {
	h.t.Helper()
	out, err := h.call(name, args)
	if err != nil {
		h.t.Fatalf("%s %v: %v", name, args, err)
	}
	return out
}

func (h *harness) fails(name string, args map[string]any, want string) {
	h.t.Helper()
	_, err := h.call(name, args)
	if err == nil || !strings.Contains(err.Error(), want) {
		h.t.Errorf("%s %v: error = %v, want %q", name, args, err, want)
	}
}

func TestLoginReadDownload(t *testing.T) {
	t.Parallel()
	base, _, _ := site(t)
	store := &secrets.Memory{}
	store.Set(context.Background(), base, "pw", "pw")
	workdir := t.TempDir()
	h := newHarness(t, base, workdir, t.TempDir(), store)

	h.must("browser.open", map[string]any{"url": base + "/login"})
	h.must("browser.click", map[string]any{"selector": "button", "fill": fill(
		"[name=id]", "me",
		"[name=pw]", expr.Secret{Name: "pw"},
	)})
	if got := h.must("browser.read", map[string]any{"selector": "a.r", "attribute": "href", "all": true}); !reflect.DeepEqual(got, []any{"/detail/1", "/detail/2"}) {
		t.Errorf("hrefs = %v", got)
	}
	if got := h.must("browser.read", map[string]any{"selector": "a.r"}); got != "one" {
		t.Errorf("first = %v", got)
	}
	if got := h.must("browser.read", map[string]any{"selector": "a.r", "attribute": "title"}); got != nil {
		t.Errorf("missing attribute = %v", got)
	}
	if got := h.must("browser.read", map[string]any{"selector": "nothing", "all": true}); !reflect.DeepEqual(got, []any{}) {
		t.Errorf("none = %v", got)
	}
	h.fails("browser.read", map[string]any{"selector": "a["}, "CSS セレクタとして読めません")

	h.must("browser.open", map[string]any{"url": "/detail/2"})
	if got := h.must("browser.read", map[string]any{"selector": "h1"}); got != "/detail/2" {
		t.Errorf("h1 = %v", got)
	}
	if got := h.must("browser.download", map[string]any{"selector": "a.pdf", "path": "pdf/2.pdf"}); got != "pdf/2.pdf" {
		t.Errorf("download = %v", got)
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "pdf", "2.pdf")); err != nil || string(data) != "%PDF-1.4 /doc/detail/2.pdf" {
		t.Errorf("pdf = %q, %v", data, err)
	}
	h.fails("browser.download", map[string]any{"selector": "a.pdf", "path": "../2.pdf"}, "path escapes")
	h.fails("browser.download", map[string]any{"selector": "h1", "path": "x.pdf"}, "ダウンロードが始まりません")
}

func TestResume(t *testing.T) {
	t.Parallel()
	base, _, _ := site(t)
	state := t.TempDir()
	first := newHarness(t, base, t.TempDir(), state, nil)
	first.must("browser.open", map[string]any{"url": base + "/login"})
	first.must("browser.click", map[string]any{"selector": "button", "fill": fill("[name=id]", "me", "[name=pw]", "pw")})
	first.must("browser.open", map[string]any{"url": "/detail/1"})
	if err := first.env.Close(); err != nil {
		t.Fatal(err)
	}

	// 保存した URL と(セッションの)Cookie から開き直す。
	again := newHarness(t, base, t.TempDir(), state, nil)
	if got := again.must("browser.read", map[string]any{"selector": "h1"}); got != "/detail/1" {
		t.Errorf("h1 = %v", got)
	}
	again.must("browser.open", map[string]any{"url": "/detail/2"})
	if got := again.must("browser.read", map[string]any{"selector": "h1"}); got != "/detail/2" {
		t.Errorf("h1 = %v", got)
	}
}

// ロケールが UTF-8 でなく、データフォルダのパスに ASCII 以外の文字があっても(日本語のユーザー名など)、
// プロファイルに残した localStorage を開き直したときに読める。
func TestResumeKeepsStorageInNonASCIIPath(t *testing.T) {
	t.Setenv("LC_ALL", "C")
	base, _, _ := site(t)
	state := filepath.Join(t.TempDir(), "状態")
	first := newHarness(t, base, t.TempDir(), state, nil)
	first.must("browser.open", map[string]any{"url": base + "/storage"})
	if got := first.must("browser.read", map[string]any{"selector": "h1"}); got != "none" {
		t.Errorf("first h1 = %v", got)
	}
	if err := first.env.Close(); err != nil {
		t.Fatal(err)
	}
	again := newHarness(t, base, t.TempDir(), state, nil)
	if got := again.must("browser.read", map[string]any{"selector": "h1"}); got != "kept" {
		t.Errorf("h1 after resume = %v", got)
	}
}

func TestWaitsUntilActionable(t *testing.T) {
	t.Parallel()
	base, _, _ := site(t)
	h := newHarness(t, base, t.TempDir(), t.TempDir(), nil)
	h.must("browser.open", map[string]any{"url": base + "/later"})
	h.must("browser.click", map[string]any{"selector": "#b"})
	if got := h.must("browser.read", map[string]any{"selector": "title"}); got != "clicked" {
		t.Errorf("title = %v", got)
	}
	h.must("browser.click", map[string]any{"selector": "#a"})

	// 待っても操作できないものは、それぞれのブラウザで並べて待つ。
	for _, c := range []struct{ sel, fill, want string }{
		{sel: ".dup", want: "2 個の要素に一致します"},
		{sel: "#hidden", want: "見えていません"},
		{sel: "#covered", want: "ほかの要素に覆われています"},
		{sel: "#nothing", want: "一致する要素がありません"},
		{fill: "#ro", want: "読み取り専用です"},
		{fill: "#sel", want: "文字を入力できる要素ではありません"},
	} {
		t.Run(c.sel+c.fill, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, base, t.TempDir(), t.TempDir(), nil)
			h.must("browser.open", map[string]any{"url": base + "/never"})
			args := map[string]any{"selector": c.sel}
			if c.fill != "" {
				args = map[string]any{"selector": "#nothing", "fill": fill(c.fill, "x")}
			}
			h.fails("browser.click", args, c.want)
		})
	}
}

func TestFill(t *testing.T) {
	t.Parallel()
	base, _, _ := site(t)
	h := newHarness(t, base, t.TempDir(), t.TempDir(), nil)
	h.must("browser.open", map[string]any{"url": base + "/form"})
	h.fails("browser.click", map[string]any{"selector": "#log", "fill": fill("#date", "tomorrow")}, "入力した値になりませんでした")
	h.must("browser.click", map[string]any{"selector": "#log", "fill": fill(
		"#text", "ab", "#date", "2026-12-04", "#area", "x\ny", "#edit", "e",
	)})
	if got := h.must("browser.read", map[string]any{"selector": "#log"}); got != `["ab","2026-12-04","x\ny","e"]` {
		t.Errorf("values = %v", got)
	}
	if got := h.must("browser.read", map[string]any{"selector": "#events"}); got != "date text date area area area edit" {
		t.Errorf("events = %q", got)
	}
	h.must("browser.click", map[string]any{"selector": "#log", "fill": fill("#text", "")})
	if got := h.must("browser.read", map[string]any{"selector": "#log"}); got != `["","2026-12-04","x\ny","e"]` {
		t.Errorf("values = %v", got)
	}
}

func TestSecretOnlyForItsOrigin(t *testing.T) {
	t.Parallel()
	base, outside, _ := site(t)
	store := &secrets.Memory{}
	store.Set(context.Background(), outside, "pw", "leaked")
	h := newHarness(t, base, t.TempDir(), t.TempDir(), store)
	h.must("browser.open", map[string]any{"url": base + "/login"})
	_, err := h.call("browser.click", map[string]any{"selector": "button", "fill": fill("[name=pw]", expr.Secret{Name: "pw"})})
	if !errors.Is(err, secrets.ErrNotFound) && (err == nil || !strings.Contains(err.Error(), secrets.ErrNotFound.Error())) {
		t.Errorf("err = %v", err)
	}
	if got := h.must("browser.read", map[string]any{"selector": "[name=pw]", "attribute": "value"}); got != nil {
		t.Errorf("filled = %v", got)
	}
	h.must("browser.open", map[string]any{"url": "/disguised"})
	_, err = h.call("browser.click", map[string]any{"selector": "button", "fill": fill("[name=pw]", expr.Secret{Name: "pw"})})
	if err == nil || !strings.Contains(err.Error(), secrets.ErrNotFound.Error()) {
		t.Errorf("disguised: err = %v", err)
	}
}

func TestStaysInsideOrigins(t *testing.T) {
	t.Parallel()
	base, outside, hits := site(t)
	h := newHarness(t, base, t.TempDir(), t.TempDir(), nil)
	h.fails("browser.open", map[string]any{"url": "/login"}, "origins の外へは移れません: about:")
	h.fails("browser.open", map[string]any{"url": outside + "/login"}, "origins の外へは移れません")
	h.must("browser.open", map[string]any{"url": base + "/links"})
	for _, sel := range []string{"#out", "#pop", "#redirect"} {
		h.fails("browser.click", map[string]any{"selector": sel}, "origins の外へは移れません")
		h.must("browser.open", map[string]any{"url": base + "/links"})
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("outside was requested %d times", n)
	}
	h.must("browser.click", map[string]any{"selector": "#hash"})
	h.must("browser.click", map[string]any{"selector": "#empty"})
	if got := h.must("browser.read", map[string]any{"selector": "#hash"}); got != "hash" {
		t.Errorf("after clicks = %v", got)
	}
}

func TestInspectWritesCleanedPage(t *testing.T) {
	t.Parallel()
	base, _, _ := site(t)
	store := &secrets.Memory{}
	store.Set(context.Background(), base, "pw", "secret-pw")
	h := newHarness(t, base, t.TempDir(), t.TempDir(), store)
	h.must("browser.open", map[string]any{"url": base + "/disguised"})
	h.must("browser.click", map[string]any{"selector": "nothing-here, button", "fill": fill(
		"[name=pw]", expr.Secret{Name: "pw"},
	)})
	pages := h.env.Inspect(context.Background())
	page := pages["browser"]
	for _, want := range []string{"URL: " + base + "/disguised", "<title>t</title>", `<input name="pw" type="password"/>`, "<button>login</button>"} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q in\n%s", want, page)
		}
	}
	for _, unwanted := range []string{"<script", "defineProperty", "secret-pw"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("unexpected %q in\n%s", unwanted, page)
		}
	}
}

func TestCleanHTML(t *testing.T) {
	t.Parallel()
	got, err := cleanHTML(`<!doctype html><html><head><title>T</title><style>p{}</style><meta charset=utf-8></head>
		<body>  <!-- c -->
		<p   style="color:red" onclick="x()" class="a">  hello
		  world </p><svg><path d="M0"/></svg><img src="data:` + strings.Repeat("あ", 300) + `">
		<input type=PASSWORD value=leak><script>1</script></body></html>`)
	if err != nil {
		t.Fatal(err)
	}
	want := `<html><head><title>T</title></head> <body><p class="a"> hello world </p><svg></svg><img src="data:` +
		strings.Repeat("あ", 195) + `…"/> <input type="PASSWORD"/></body></html>`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// examples のタスクを、サービスに登録・承認して、本物の実行器と操作で模擬の世界に向けて動かす。
// 世界は example.com の各サイト、LLM と Jev の代役、MCP サーバーからなり、すべてテストの中に立てる。
// ブラウザを起動できない環境では、CI でなければブラウザを使うタスクを飛ばす。
package examples_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/pdftest"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
	"github.com/macrat/agentic-andy/internal/store"
)

// listing は求人サイトの求人。remote なら応募条件を満たす。
type listing struct {
	id, title string
	remote    bool
}

var listings = []listing{
	{"A-101", "Go エンジニア", true},
	{"A-102", "QA エンジニア", false},
	{"A-103", "SRE", true},
	{"A-104", "データ基盤", true},
	{"A-105", "PM", true},
}

var headlines = []string{"円相場が小幅に反発", "新型ロケットの打ち上げ成功", "AI 規制法案が成立"}

// world は、1 つのタスクを動かす模擬の世界。サイトの URL はテストごとに変わる。
type world struct {
	t *testing.T
	// hosts は examples の URL を模擬のサイトの URL に置き換える。
	hosts *strings.Replacer
	dir   string
	svc   *service.Service

	mu           sync.Mutex
	applications map[string]string
	// calls は MCP のツールの名前ごとの、渡された引数。
	calls map[string][]any
}

func page(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><body>%s</body>`, body)
}

func serve(t *testing.T, h http.Handler) string {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

// newWorld は世界を立てる。news は news.example.com の中身。
func newWorld(t *testing.T, news []string) *world {
	w := &world{t: t, dir: t.TempDir(), applications: map[string]string{}, calls: map[string][]any{}}
	jobs := serve(t, w.jobSite())
	search := serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := html.EscapeString(r.URL.Query().Get("q"))
		var b strings.Builder
		for i := range 3 {
			fmt.Fprintf(&b, `<div class="result">%s に関する記事 %d</div>`, q, i+1)
		}
		page(rw, b.String())
	}))
	newsSite := serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		for _, h := range news {
			fmt.Fprintf(&b, "<article><h2>%s</h2></article>", h)
		}
		page(rw, b.String())
	}))
	directory := serve(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page"))
		n = max(n, 1)
		var b strings.Builder
		b.WriteString("<table>")
		for i := range 3 {
			fmt.Fprintf(&b, `<tr><td class="name">会員%d</td></tr>`, (n-1)*3+i+1)
		}
		b.WriteString("</table>")
		if n < 4 {
			fmt.Fprintf(&b, `<a rel="next" href="/list?page=%d">次へ</a>`, n+1)
		}
		page(rw, b.String())
	}))
	w.hosts = strings.NewReplacer(
		"https://search.example.com", search,
		"https://news.example.com", newsSite,
		"https://directory.example.com", directory,
		"https://example.com", jobs,
	)

	svc, err := service.Open(service.Options{
		Dir:      w.dir,
		Secrets:  &secrets.Memory{},
		Families: ops.Families,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sleep:    func(context.Context, time.Time) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	w.svc = svc

	ai := serve(t, fakeai.AI{Generate: generate, Decide: decide}.Handler())
	mcp := serve(t, w.mcpServers())
	ctx := context.Background()
	for name, value := range map[string]string{"example_user": "andy", "example_password": "s3cret!"} {
		if err := svc.SetSecret(ctx, jobs, name, value); err != nil {
			t.Fatal(err)
		}
	}
	err = svc.PutSettings(ctx, map[string]json.RawMessage{
		"llm": json.RawMessage(fmt.Sprintf(`{"model": "fake/m", "providers": {"fake": {"type": "openai", "baseURL": "%[1]s/v1"}}, "jev": {"baseURL": "%[1]s/v1"}}`, ai)),
		"mcp": json.RawMessage(fmt.Sprintf(`{"accounting": {"url": "%[1]s/accounting"}, "slack": {"url": "%[1]s/slack"}, "gmail": {"url": "%[1]s/gmail"}}`, mcp)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// jobSite は、ログインしないと使えない求人サイト。応募を applications に記録する。
func (w *world) jobSite() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(rw http.ResponseWriter, r *http.Request) {
		page(rw, `<form method="post"><input id="user" name="user"><input id="password" name="password" type="password"><button type="submit">ログイン</button></form>`)
	})
	mux.HandleFunc("POST /login", func(rw http.ResponseWriter, r *http.Request) {
		if r.FormValue("user") != "andy" || r.FormValue("password") != "s3cret!" {
			page(rw, `<p class="error">ID かパスワードが違います</p>`)
			return
		}
		http.SetCookie(rw, &http.Cookie{Name: "sid", Value: "ok", Path: "/", HttpOnly: true})
		http.Redirect(rw, r, "/", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /{$}", func(rw http.ResponseWriter, r *http.Request) {
		page(rw, "<h1>マイページ</h1>")
	})
	mux.HandleFunc("GET /search", func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		var b strings.Builder
		for _, l := range listings {
			if strings.Contains(l.title, q) {
				fmt.Fprintf(&b, `<div class="result"><a href="/listings/%s">%s</a></div>`, l.id, l.title)
			}
		}
		page(rw, b.String())
	})
	// byID は、パスの id の求人を f に渡す。なければ 404。
	byID := func(f func(http.ResponseWriter, *http.Request, listing)) http.HandlerFunc {
		return func(rw http.ResponseWriter, r *http.Request) {
			i := slices.IndexFunc(listings, func(l listing) bool { return l.id == r.PathValue("id") })
			if i < 0 {
				http.NotFound(rw, r)
				return
			}
			f(rw, r, listings[i])
		}
	}
	mux.HandleFunc("GET /listings/{id}", byID(func(rw http.ResponseWriter, r *http.Request, l listing) {
		page(rw, fmt.Sprintf(`<h1>%s</h1><span id="listing-id">%s</span>`+
			`<a class="pdf" href="/listings/%[2]s/doc.pdf">募集要項</a><a class="apply" href="/listings/%[2]s/apply">応募する</a>`, l.title, l.id))
	}))
	mux.HandleFunc("GET /listings/{id}/doc.pdf", byID(func(rw http.ResponseWriter, r *http.Request, l listing) {
		style := "週5日出社"
		if l.remote {
			style = "フルリモート可"
		}
		rw.Header().Set("Content-Type", "application/pdf")
		rw.Header().Set("Content-Disposition", "attachment; filename="+l.id+".pdf")
		rw.Write(pdftest.Text([]string{"求人番号 " + l.id, "職種: " + l.title, "勤務形態: " + style}, []string{"応募条件: 実務経験3年以上"}))
	}))
	mux.HandleFunc("GET /listings/{id}/apply", func(rw http.ResponseWriter, r *http.Request) {
		page(rw, `<form method="post"><textarea name="message"></textarea><button class="send">送信</button></form>`)
	})
	mux.HandleFunc("POST /listings/{id}/apply", byID(func(rw http.ResponseWriter, r *http.Request, l listing) {
		w.mu.Lock()
		// フォームは改行を CRLF で送るので、書いた文と比べられるようにそろえる。
		w.applications[l.id] = strings.ReplaceAll(r.FormValue("message"), "\r\n", "\n")
		w.mu.Unlock()
		http.Redirect(rw, r, "/listings/"+l.id+"/applied", http.StatusSeeOther)
	}))
	mux.HandleFunc("GET /listings/{id}/applied", func(rw http.ResponseWriter, r *http.Request) {
		page(rw, `<p class="done">応募を受け付けました</p>`)
	})
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("sid"); !strings.HasPrefix(r.URL.Path, "/login") && (err != nil || c.Value != "ok") {
			http.Redirect(rw, r, "/login", http.StatusSeeOther)
			return
		}
		mux.ServeHTTP(rw, r)
	})
}

var invoiceFields = regexp.MustCompile(`請求元: ([^"\\\n]+)|合計: ([\d,]+)|支払期限: (\d{4}-\d{2}-\d{2})`)

// generate は、schema がなければ指示と入力をそのまま返し、あれば請求書の項目を拾う。
func generate(prompt string, schema map[string]any) any {
	if schema == nil {
		return "[生成] " + prompt
	}
	// 添えたスキャンの PDF は、読み取った文字に置き換える
	scans.Range(func(marker, text any) bool {
		prompt = strings.ReplaceAll(prompt, marker.(string), text.(string))
		return true
	})
	out := map[string]any{}
	for _, m := range invoiceFields.FindAllStringSubmatch(prompt, -1) {
		switch {
		case m[1] != "":
			out["vendor"] = m[1]
		case m[2] != "":
			out["amount"], _ = strconv.Atoi(strings.ReplaceAll(m[2], ",", ""))
		default:
			out["due"] = m[3]
		}
	}
	return out
}

// scans は、スキャンした(文字を取り出せない)PDF を LLM に添えたときの印(fakeai.Attachment)から、LLM が読み取る文字への対応。
var scans sync.Map

// scanned は、行を画像として載せたつもりの、文字を取り出せない PDF を作る。LLM に添えると行を読み取る。
func scanned(lines ...string) []byte {
	text := strings.Join(lines, "\n")
	data := pdftest.Build("% " + strings.Join(lines, " | "))
	scans.Store(fakeai.Attachment("application/pdf", len(data)), text)
	return data
}

// decide は、文言から応募条件と返信の有無を決める。
func decide(state any, key string, _ fakeai.Question) any {
	b, _ := json.Marshal(state)
	yes := map[string]string{"eligible": "フルリモート可", "replied": `"from":"client"`}[key]
	if yes != "" && strings.Contains(string(b), yes) {
		return 0.93
	}
	return 0.04
}

type bill struct {
	Vendor string `json:"vendor"`
	Amount int    `json:"amount"`
	Due    string `json:"due_date"`
}

type billID struct {
	ID string `json:"id"`
}

type post struct {
	Channel string `json:"channel"`
	Text    string `json:"text"`
}

type mail struct {
	From string `json:"from"`
	Body string `json:"body"`
}

type thread struct {
	ID string `json:"thread_id"`
}

type threadView struct {
	Messages []mail `json:"messages"`
}

type reply struct {
	ID   string `json:"thread_id"`
	To   string `json:"to"`
	Body string `json:"body"`
}

func text(s string) *sdk.CallToolResult {
	return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: s}}}
}

// tool は、呼ばれた内容を calls に記録するツールを足す。
func tool[In, Out any](w *world, s *sdk.Server, name string, f func(In) (*sdk.CallToolResult, Out)) {
	sdk.AddTool(s, &sdk.Tool{Name: name}, func(_ context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		w.mu.Lock()
		w.calls[name] = append(w.calls[name], in)
		w.mu.Unlock()
		res, out := f(in)
		return res, out, nil
	})
}

// mcpServers は、パス /accounting・/slack・/gmail の MCP サーバー(Streamable HTTP)。
// gmail のスレッドには、一度催促すると相手から返信が来る。
func (w *world) mcpServers() http.Handler {
	accounting := sdk.NewServer(&sdk.Implementation{Name: "accounting"}, nil)
	tool(w, accounting, "create_bill", func(b bill) (*sdk.CallToolResult, billID) { return nil, billID{"BILL-" + b.Due} })
	slack := sdk.NewServer(&sdk.Implementation{Name: "slack"}, nil)
	tool(w, slack, "send_message", func(post) (*sdk.CallToolResult, any) { return text("posted"), nil })
	gmail := sdk.NewServer(&sdk.Implementation{Name: "gmail"}, nil)
	tool(w, gmail, "get_thread", func(thread) (*sdk.CallToolResult, threadView) {
		messages := []mail{{"me", "お見積りの件、ご確認いただけましたか"}}
		if len(called[reply](w, "reply")) > 0 {
			messages = append(messages, mail{"client", "確認しました。発注します"})
		}
		return nil, threadView{messages}
	})
	tool(w, gmail, "reply", func(reply) (*sdk.CallToolResult, any) { return text("sent"), nil })
	servers := map[string]*sdk.Server{"/accounting": accounting, "/slack": slack, "/gmail": gmail}
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server { return servers[r.URL.Path] }, nil)
}

// called は、名前が name のツールに渡した引数を呼んだ順に返す。
func called[T any](w *world, name string) []T {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]T, len(w.calls[name]))
	for i, c := range w.calls[name] {
		out[i] = c.(T)
	}
	return out
}

// put は、タスク name に入力のファイルをアーティファクトとして置く。
func (w *world) put(name, artifact string, data []byte) {
	w.t.Helper()
	if _, err := w.svc.PutArtifact(context.Background(), name, artifact, bytes.NewReader(data)); err != nil {
		w.t.Fatal(err)
	}
}

// openStore は、サービスと同じデータを直接開く。共有する値は外から触る API がないので、テストの準備と確かめに使う。
func (w *world) openStore() *store.Store {
	w.t.Helper()
	st, err := store.Open(filepath.Join(w.dir, "andy.db"))
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { st.Close() })
	return st
}

// setValue は共有する値を置く。
func (w *world) setValue(name, key string, value any) {
	w.t.Helper()
	raw, _ := json.Marshal(value)
	if err := w.openStore().SetValue(context.Background(), name, key, raw); err != nil {
		w.t.Fatal(err)
	}
}

// values は共有する値の置き場 name の中身。
func (w *world) values(name string) []store.Entry {
	w.t.Helper()
	list, err := w.openStore().Values(context.Background(), name)
	if err != nil {
		w.t.Fatal(err)
	}
	return list
}

// readJSON は、タスク name のいちばん新しい artifact のアーティファクトを JSON として v に読む。
func (w *world) readJSON(name, artifact string, v any) {
	w.t.Helper()
	if err := json.Unmarshal([]byte(w.read(name, artifact)), v); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) read(name, artifact string) string {
	w.t.Helper()
	ctx := context.Background()
	list, err := w.svc.Artifacts(ctx, service.ArtifactFilter{Task: name, Name: artifact})
	if err != nil || len(list) == 0 {
		w.t.Fatalf("artifact %s: %v", artifact, err)
	}
	f, _, err := w.svc.OpenArtifact(ctx, list[0].Run, artifact)
	if err != nil {
		w.t.Fatal(err)
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		w.t.Fatal(err)
	}
	return string(b)
}

// run は examples の name.json を登録・承認して params で動かし、終わるのを待って、出力かエラーを返す。
// 待つステップはすぐに終わる。
func (w *world) run(name string, params map[string]any) (any, error) {
	w.t.Helper()
	return w.start(name, params, false)
}

// start は run と同じだが、trial なら承認せずに試しに動かす。
func (w *world) start(name string, params map[string]any, trial bool) (any, error) {
	w.t.Helper()
	raw, err := os.ReadFile(name + ".json")
	if err != nil {
		w.t.Fatal(err)
	}
	ctx := context.Background()
	rev, err := w.svc.PutDraft(ctx, name, []byte(w.hosts.Replace(string(raw))))
	if err != nil {
		w.t.Fatal(err)
	}
	begin := w.svc.Trial
	if !trial {
		if err := w.svc.Approve(ctx, name, rev.Version); err != nil {
			w.t.Fatal(err)
		}
		begin = w.svc.Start
	}
	notify, cancel := w.svc.Subscribe()
	defer cancel()
	id, err := begin(ctx, name, params)
	if err != nil {
		w.t.Fatal(err)
	}
	timeout := time.After(time.Minute)
	for {
		r, err := w.svc.Run(ctx, id)
		if err != nil {
			w.t.Fatal(err)
		}
		switch r.State {
		case store.Done:
			var out any
			if err := json.Unmarshal(r.Output, &out); err != nil {
				w.t.Fatal(err)
			}
			return out, nil
		case store.Failed:
			var re service.RunError
			if err := json.Unmarshal(r.Error, &re); err != nil {
				w.t.Fatal(err)
			}
			if os.Getenv("CI") == "" && strings.Contains(re.Message, browser.ErrLaunch.Error()) {
				w.t.Skip(re.Message)
			}
			return nil, errors.New(re.Message)
		}
		select {
		case <-notify:
		case <-timeout:
			w.t.Fatalf("%s did not finish: %s", name, r.State)
		}
	}
}

func (w *world) must(name string, params map[string]any) any {
	w.t.Helper()
	out, err := w.run(name, params)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Errorf("%s = %s, want %s", what, g, w)
	}
}

// すべての example にテストがある。
func TestEveryExampleIsTested(t *testing.T) {
	t.Parallel()
	tested := []string{"apply-listings", "csv-report", "daily-digest", "follow-up", "invoice-inbox", "paginate"}
	files, _ := filepath.Glob("*.json")
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(f, ".json"))
	}
	if !reflect.DeepEqual(names, tested) {
		t.Errorf("examples = %v, tested = %v", names, tested)
	}
}

// 応募済みの求人を飛ばし、応募条件を満たすものだけに limit 件まで応募する。
func TestApplyListings(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	const name = "apply-listings"
	w.put(name, "template.txt", []byte("貴社の求人に応募します"))
	w.setValue("applied-listings", "A-101", "前回の応募")
	out := w.must(name, map[string]any{"keyword": "", "limit": 2})
	equal(t, "output", out, map[string]any{"i": 4, "sent": 2, "errors": []any{}})
	w.mu.Lock()
	defer w.mu.Unlock()
	if got := slices.Sorted(maps.Keys(w.applications)); !reflect.DeepEqual(got, []string{"A-103", "A-104"}) {
		t.Errorf("applied = %v", got)
	}
	for id, message := range w.applications {
		if !strings.Contains(message, "貴社の求人に応募します") || !strings.Contains(message, "勤務形態: フルリモート可") {
			t.Errorf("%s: message = %q", id, message)
		}
		if sent := w.values("applied-listings"); !slices.ContainsFunc(sent, func(v store.Entry) bool {
			return v.Key == id && string(v.Value) == strconv.Quote(message)
		}) {
			t.Errorf("applied-listings に %s の応募文がありません: %v", id, sent)
		}
	}
}

// 試しに動かすと、ログインして読み、文章を作るところまで動き、送信も送信済みの記録もしない。
func TestApplyListingsTrial(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	const name = "apply-listings"
	w.put(name, "template.txt", []byte("貴社の求人に応募します"))
	out, err := w.start(name, map[string]any{"keyword": "", "limit": 2}, true)
	if err != nil {
		t.Fatal(err)
	}
	// 送ったことにして数えるが、実際には送っていない
	equal(t, "output", out, map[string]any{"i": 3, "sent": 2, "errors": []any{}})
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.applications) != 0 {
		t.Errorf("applied = %v", w.applications)
	}
	if sent := w.values("applied-listings"); len(sent) != 0 {
		t.Errorf("applied-listings = %v", sent)
	}
}

// 会社ごとの検索結果を要約して、1 つの報告にまとめる。
func TestCSVReport(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	const name = "csv-report"
	w.put(name, "companies.csv", []byte("name\n物流商事\n製造工業\n"))
	w.must(name, nil)
	report := w.read(name, "report.md")
	for _, want := range []string{"## 物流商事\n\n[生成] ", "物流商事 に関する記事 3", "## 製造工業\n\n", "製造工業 に関する記事 1"} {
		if !strings.Contains(report, want) {
			t.Errorf("report.md does not contain %q:\n%s", want, report)
		}
	}
}

// 見出しを要約して Slack に送る。ページの構造が変わって見出しがなければ、送らずに失敗する。
func TestDailyDigest(t *testing.T) {
	t.Parallel()
	t.Run("見出しがある", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, headlines)
		w.must("daily-digest", nil)
		posts := called[post](w, "send_message")
		if len(posts) != 1 || posts[0].Channel != "#news" || !strings.Contains(posts[0].Text, headlines[2]) {
			t.Errorf("posts = %v", posts)
		}
	})
	t.Run("見出しがない", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, nil)
		_, err := w.run("daily-digest", nil)
		if err == nil || !strings.Contains(err.Error(), "見出しが見つからない") {
			t.Errorf("error = %v", err)
		}
		if posts := called[post](w, "send_message"); len(posts) != 0 {
			t.Errorf("posts = %v", posts)
		}
	})
}

// 返信が来るまで催促し、来たら止める。
func TestFollowUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	out := w.must("follow-up", map[string]any{"to": "client@example.com", "thread": "T-1"})
	equal(t, "output", out, map[string]any{"attempts": 2, "replied": true})
	replies := called[reply](w, "reply")
	if len(replies) != 1 {
		t.Fatalf("replies = %v", replies)
	}
	if r := replies[0]; r.ID != "T-1" || r.To != "client@example.com" || !strings.Contains(r.Body, "お見積りの件") {
		t.Errorf("reply = %+v", r)
	}
	if n := len(called[thread](w, "get_thread")); n != 2 {
		t.Errorf("get_thread was called %d times", n)
	}
}

// 受信箱の請求書 PDF を読み、会計に登録する。
func TestInvoiceInbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	const name = "invoice-inbox"
	invoices := []bill{{"株式会社サンプル", 12345, "2026-12-31"}, {"見本商店", 800, "2027-01-15"}, {"例示運輸", 1500000, "2027-02-28"}}
	for i, b := range invoices {
		lines := []string{"請求書", "請求元: " + b.Vendor, "合計: " + strconv.Itoa(b.Amount) + " 円", "支払期限: " + b.Due}
		// 最後の請求書はスキャンしたもので、文字を取り出せないので LLM が PDF を読む
		pdf := pdftest.Text(lines)
		if i == len(invoices)-1 {
			pdf = scanned(lines...)
		}
		w.put(name, fmt.Sprintf("%d.pdf", i), pdf)
	}
	w.put(name, "memo.txt", []byte("PDF ではない"))
	w.must(name, nil)

	got := called[bill](w, "create_bill")
	slices.SortFunc(got, func(a, b bill) int { return strings.Compare(a.Due, b.Due) })
	equal(t, "bills", got, invoices)
	var processed []map[string]any
	w.readJSON(name, "processed.json", &processed)
	for i, p := range processed {
		equal(t, "processed", p, map[string]any{"file": fmt.Sprintf("inbox/%d.pdf", i), "bill": map[string]any{"id": "BILL-" + invoices[i].Due}})
	}
}

// 次のページへのリンクがなくなるまでたどり、すべての名前を集める。
func TestPaginate(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	equal(t, "output", w.must("paginate", nil), 12)
	var names []string
	w.readJSON("paginate", "names.json", &names)
	if len(names) != 12 || names[0] != "会員1" || names[11] != "会員12" {
		t.Errorf("names = %v", names)
	}
}

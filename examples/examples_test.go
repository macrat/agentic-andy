// examples のタスクを、本物の実行器と操作で、模擬の世界に向けて動かす。
// 世界は example.com の各サイト、LLM と Jev の代役、MCP サーバーからなり、すべてテストの中に立てる。
// ブラウザを起動できない環境では、CI でなければブラウザを使うタスクを飛ばす。
package examples_test

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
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
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/pdftest"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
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

type mcpCall struct {
	Tool string
	Args any
}

// world は、1 つのタスクを動かす模擬の世界。サイトの URL はテストごとに変わる。
type world struct {
	t *testing.T
	// hosts は examples の URL を模擬のサイトの URL に置き換える。
	hosts    *strings.Replacer
	jobs     string
	secrets  *secrets.Memory
	settings map[string]json.RawMessage

	mu           sync.Mutex
	applications map[string]string
	calls        []mcpCall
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
	w := &world{t: t, secrets: &secrets.Memory{}, applications: map[string]string{}}
	w.jobs = serve(t, w.jobSite())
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
		"https://example.com", w.jobs,
	)

	ai := serve(t, fakeai.AI{Generate: generate, Decide: decide}.Handler())
	mcp := serve(t, w.mcpServers())
	for name, value := range map[string]string{"example_user": "andy", "example_password": "s3cret!"} {
		if err := w.secrets.Set(context.Background(), w.jobs, name, value); err != nil {
			t.Fatal(err)
		}
	}
	w.settings = map[string]json.RawMessage{}
	for section, v := range map[string]any{
		"llm": map[string]any{
			"model":     "fake/m",
			"providers": map[string]any{"fake": map[string]any{"type": "openai", "baseURL": ai + "/v1"}},
			"jev":       map[string]any{"baseURL": ai + "/v1"},
		},
		"mcp": map[string]any{
			"accounting": map[string]any{"url": mcp + "/accounting"},
			"slack":      map[string]any{"url": mcp + "/slack"},
			"gmail":      map[string]any{"url": mcp + "/gmail"},
		},
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.settings[section] = raw
	}
	if errs := ops.Catalog.CheckSettings(w.settings); len(errs) > 0 {
		t.Fatal(errs)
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
		w.calls = append(w.calls, mcpCall{name, in})
		w.mu.Unlock()
		res, out := f(in)
		return res, out, nil
	})
}

// mcpServers は、パス /accounting・/slack・/gmail の MCP サーバー(Streamable HTTP)。
// gmail のスレッドには、一度催促すると相手から返信が来る。
func (w *world) mcpServers() http.Handler {
	accounting := sdk.NewServer(&sdk.Implementation{Name: "accounting"}, nil)
	tool(w, accounting, "create_bill", func(b bill) (*sdk.CallToolResult, struct {
		ID string `json:"id"`
	}) {
		return nil, struct {
			ID string `json:"id"`
		}{"BILL-" + b.Due}
	})
	slack := sdk.NewServer(&sdk.Implementation{Name: "slack"}, nil)
	tool(w, slack, "send_message", func(post) (*sdk.CallToolResult, any) { return text("posted"), nil })
	gmail := sdk.NewServer(&sdk.Implementation{Name: "gmail"}, nil)
	tool(w, gmail, "get_thread", func(thread) (*sdk.CallToolResult, struct {
		Messages []mail `json:"messages"`
	}) {
		messages := []mail{{"me", "お見積りの件、ご確認いただけましたか"}}
		if len(w.called("reply")) > 0 {
			messages = append(messages, mail{"client", "確認しました。発注します"})
		}
		return nil, struct {
			Messages []mail `json:"messages"`
		}{messages}
	})
	tool(w, gmail, "reply", func(reply) (*sdk.CallToolResult, any) { return text("sent"), nil })
	servers := map[string]*sdk.Server{"/accounting": accounting, "/slack": slack, "/gmail": gmail}
	return sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server { return servers[r.URL.Path] }, nil)
}

// called は、名前が tool のツールに渡した引数を呼んだ順に返す。
func (w *world) called(tool string) []any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []any
	for _, c := range w.calls {
		if c.Tool == tool {
			out = append(out, c.Args)
		}
	}
	return out
}

// run は examples の name.json を、workdir を作業フォルダにして動かす。待つステップはすぐに終わる。
func (w *world) run(name, workdir string, params map[string]any) (any, error) {
	w.t.Helper()
	raw, err := os.ReadFile(name + ".json")
	if err != nil {
		w.t.Fatal(err)
	}
	task, err := scenario.LoadTask([]byte(w.hosts.Replace(string(raw))), ops.Catalog)
	if err != nil {
		w.t.Fatal(err)
	}
	root, err := os.OpenRoot(workdir)
	if err != nil {
		w.t.Fatal(err)
	}
	defer root.Close()
	env := &op.Env{RunID: name, Workdir: root, Origins: task.Scenario.Origins, Secrets: w.secrets,
		Settings: w.settings, StateDir: w.t.TempDir()}
	defer env.Close()
	r := &runner.Runner{
		Scenario: task.Scenario,
		Journal:  &runner.MemoryJournal{},
		Env:      env,
		Sleep:    func(context.Context, time.Time) error { return nil },
		Event:    func(e runner.Event) { w.t.Logf("%+v", e) },
	}
	// サービスと同じく、引数は JSON から読んだ値で渡す。
	rawParams, err := json.Marshal(params)
	if err != nil {
		w.t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawParams, &decoded); err != nil {
		w.t.Fatal(err)
	}
	out, err := r.Run(context.Background(), decoded)
	if err != nil {
		if os.Getenv("CI") == "" && strings.Contains(err.Error(), "ブラウザを起動できません") {
			w.t.Skip(err)
		}
		return nil, env.Redact(err)
	}
	return out, nil
}

func (w *world) must(name, workdir string, params map[string]any) any {
	w.t.Helper()
	out, err := w.run(name, workdir, params)
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func write(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
	dir := t.TempDir()
	write(t, dir, "template.txt", []byte("貴社の求人に応募します"))
	write(t, dir, "sent-A-101", []byte("前回の応募"))
	out := w.must("apply-listings", dir, map[string]any{"keyword": "", "limit": 2})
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
		if sent := read(t, dir, "sent-"+id); sent != message {
			t.Errorf("sent-%s = %q, want %q", id, sent, message)
		}
	}
}

// 会社ごとの検索結果を要約して、1 つの報告にまとめる。
func TestCSVReport(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	dir := t.TempDir()
	write(t, dir, "companies.csv", []byte("name\n物流商事\n製造工業\n"))
	w.must("csv-report", dir, nil)
	report := read(t, dir, "report.md")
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
		w.must("daily-digest", t.TempDir(), nil)
		posts := w.called("send_message")
		if len(posts) != 1 || posts[0].(post).Channel != "#news" || !strings.Contains(posts[0].(post).Text, headlines[2]) {
			t.Errorf("posts = %v", posts)
		}
	})
	t.Run("見出しがない", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, nil)
		_, err := w.run("daily-digest", t.TempDir(), nil)
		if err == nil || !strings.Contains(err.Error(), "見出しが見つからない") {
			t.Errorf("error = %v", err)
		}
		if posts := w.called("send_message"); len(posts) != 0 {
			t.Errorf("posts = %v", posts)
		}
	})
}

// 返信が来るまで催促し、来たら止める。
func TestFollowUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	out := w.must("follow-up", t.TempDir(), map[string]any{"to": "client@example.com", "thread": "T-1"})
	equal(t, "output", out, map[string]any{"attempts": 2, "replied": true})
	replies := w.called("reply")
	if len(replies) != 1 {
		t.Fatalf("replies = %v", replies)
	}
	if r := replies[0].(reply); r.ID != "T-1" || r.To != "client@example.com" || !strings.Contains(r.Body, "お見積りの件") {
		t.Errorf("reply = %+v", r)
	}
	if n := len(w.called("get_thread")); n != 2 {
		t.Errorf("get_thread was called %d times", n)
	}
}

// 受信箱の請求書 PDF を読み、会計に登録する。
func TestInvoiceInbox(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	dir := t.TempDir()
	invoices := []bill{{"株式会社サンプル", 12345, "2026-12-31"}, {"見本商店", 800, "2027-01-15"}, {"例示運輸", 1500000, "2027-02-28"}}
	for i, b := range invoices {
		write(t, dir, fmt.Sprintf("inbox/%d.pdf", i), pdftest.Text([]string{
			"請求書", "請求元: " + b.Vendor, "合計: " + strconv.Itoa(b.Amount) + " 円", "支払期限: " + b.Due,
		}))
	}
	write(t, dir, "inbox/memo.txt", []byte("PDF ではない"))
	w.must("invoice-inbox", dir, nil)

	var got []bill
	for _, c := range w.called("create_bill") {
		got = append(got, c.(bill))
	}
	slices.SortFunc(got, func(a, b bill) int { return strings.Compare(a.Due, b.Due) })
	equal(t, "bills", got, invoices)
	var processed []map[string]any
	if err := json.Unmarshal([]byte(read(t, dir, "processed.json")), &processed); err != nil {
		t.Fatal(err)
	}
	for i, p := range processed {
		equal(t, "processed", p, map[string]any{"file": fmt.Sprintf("inbox/%d.pdf", i), "bill": map[string]any{"id": "BILL-" + invoices[i].Due}})
	}
}

// 次のページへのリンクがなくなるまでたどり、すべての名前を集める。
func TestPaginate(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	dir := t.TempDir()
	equal(t, "output", w.must("paginate", dir, nil), 12)
	var names []string
	if err := json.Unmarshal([]byte(read(t, dir, "names.json")), &names); err != nil {
		t.Fatal(err)
	}
	if len(names) != 12 || names[0] != "会員1" || names[11] != "会員12" {
		t.Errorf("names = %v", names)
	}
}

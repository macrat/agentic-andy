package app

// 実際の運用を想定したシナリオを、本物のブラウザ・PDF・スケジューラーと、
// ダミーの OpenAI 互換サーバー・Jev 互換サーバー・案件サイトで通しで動かす。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/macrat/agentic-andy/internal/testutil"
)

// portal は、ログインして案件を検索し、詳細ページの PDF を読んで応募する案件サイト。
// 案件 1・3・4 の PDF には「リモート可」と書いてある。
type portal struct {
	*httptest.Server
	mu      sync.Mutex
	applied map[string][]string // 案件の番号ごとの応募の本文
	price   int
	queries []string
}

func newPortal(t *testing.T) *portal {
	p := &portal{applied: map[string][]string{}, price: 1000}
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>portal</title></head><body>%s</body></html>", body)
	}
	loggedIn := func(w http.ResponseWriter, r *http.Request) bool {
		if c, err := r.Cookie("sid"); err != nil || c.Value != "ok" {
			http.Error(w, "login first", http.StatusForbidden)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form method="post" action="/login"><input id="user" name="user"><input id="pass" name="pass" type="password"><button id="login">ログイン</button></form>`)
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
		if !loggedIn(w, r) {
			return
		}
		q := r.URL.Query()
		if q.Get("q") == "" {
			page(w, `<form id="search" action="/search"><input id="q" name="q"><select id="area" name="area"><option value="">全国</option><option value="tokyo">東京</option></select><button id="find">検索</button></form>`)
			return
		}
		p.mu.Lock()
		p.queries = append(p.queries, q.Get("q")+"/"+q.Get("area"))
		p.mu.Unlock()
		var b strings.Builder
		b.WriteString(`<ul id="results">`)
		for n := 1; n <= 5; n++ {
			fmt.Fprintf(&b, `<li><a class="item" href="/detail/%d">案件 %d</a></li>`, n, n)
		}
		b.WriteString(`</ul>`)
		page(w, b.String())
	})
	mux.HandleFunc("GET /detail/{n}", func(w http.ResponseWriter, r *http.Request) {
		if !loggedIn(w, r) {
			return
		}
		n := r.PathValue("n")
		page(w, fmt.Sprintf(`<h1>案件 %[1]s</h1><a id="pdf" href="/file/%[1]s.pdf">募集要項</a>
			<form method="post" action="/detail/%[1]s/apply"><textarea id="body" name="body"></textarea><button id="apply">応募する</button></form>`, n))
	})
	mux.HandleFunc("POST /detail/{n}/apply", func(w http.ResponseWriter, r *http.Request) {
		if !loggedIn(w, r) {
			return
		}
		p.mu.Lock()
		p.applied[r.PathValue("n")] = append(p.applied[r.PathValue("n")], r.FormValue("body"))
		p.mu.Unlock()
		page(w, `<p id="done">応募しました</p>`)
	})
	mux.HandleFunc("GET /file/{name}", func(w http.ResponseWriter, r *http.Request) {
		if !loggedIn(w, r) {
			return
		}
		n := strings.TrimSuffix(r.PathValue("name"), ".pdf")
		style := "出社必須"
		if n == "1" || n == "3" || n == "4" {
			style = "リモート可"
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Header().Set("Content-Disposition", "attachment; filename="+r.PathValue("name"))
		w.Write(testutil.PDF("募集要項 案件 "+n, "勤務形態: "+style))
	})
	mux.HandleFunc("GET /price", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		page(w, fmt.Sprintf(`<p>価格 <span id="price">%d</span> 円</p>`, p.price))
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *portal) appliedTo() map[string][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string][]string{}
	for k, v := range p.applied {
		out[k] = slices.Clone(v)
	}
	return out
}

// operationEnv はアプリと、ダミーの LLM(判断用 judge と文章用 writer のモデル)・Jev・案件サイト。
type operationEnv struct {
	*env
	a      *App
	jev    *fakeai.Jev
	portal *portal
}

func openOperation(t *testing.T) *operationEnv {
	t.Helper()
	if _, err := browser.FindBrowser(); err != nil {
		t.Skip(err)
	}
	e := newEnv(t)
	// 判断用のモデルは、PDF に「リモート可」とあれば当てはまると答える。文章用のモデルは応募文を書く。
	e.llm.Answer("judge", func(r fakeai.Request) fakeai.Reply {
		return fakeai.Reply{Text: fmt.Sprintf(`{"ok": %t, "reason": "勤務形態を見た"}`, strings.Contains(r.Text, "リモート可"))}
	})
	e.llm.Answer("writer", func(r fakeai.Request) fakeai.Reply {
		return fakeai.Reply{Text: "はじめまして。貴社の案件に応募します。"}
	})
	e.llm.Answer("summary", func(r fakeai.Request) fakeai.Reply {
		_, rest, _ := strings.Cut(r.Text, "募集要項")
		first, _, _ := strings.Cut(rest, "\n")
		return fakeai.Reply{Text: "要約: " + strings.TrimSpace(first)}
	})
	jev := fakeai.NewJev()
	jev.Key = "jev-key"
	js := httptest.NewServer(jev)
	t.Cleanup(js.Close)

	a, err := Open(Options{DataDir: e.dir, Secrets: e.keys})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	s, _ := a.Settings()
	s.Connections = []engine.Connection{
		{Name: "fake", Provider: "openai-compatible", BaseURL: e.url},
		{Name: "typesafe", Provider: "typesafe", BaseURL: js.URL + "/v1"},
	}
	s.Coordinator = "fake/fake-model"
	if err := a.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	if err := a.SetConnectionKey("typesafe", "jev-key"); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			msgs, _ := a.db.Chat(0, 100)
			for _, m := range msgs {
				t.Logf("チャット: %s %s %s", m.Role, m.CardKind, m.Text)
			}
		}
	})
	return &operationEnv{env: e, a: a, jev: jev, portal: newPortal(t)}
}

// run はタスクを人が保存したものとして登録し、「今すぐ実行」して終わるまで待つ。
func (o *operationEnv) run(t *testing.T, title, scenarioJSON string, status string) (*store.Run, *scenario.Report) {
	t.Helper()
	res, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: title, Scenario: json.RawMessage(scenarioJSON), Triggers: []Trigger{}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := o.a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	if err != nil {
		t.Fatal(err)
	}
	var rep scenario.Report
	json.Unmarshal(mustTaskReport(t, o.a, res.Task.ID), &rep)
	return o.wait(t, run.ID, status), &rep
}

func (o *operationEnv) wait(t *testing.T, id, status string) *store.Run {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)

	for time.Now().Before(deadline) {
		r, _ := o.a.db.Run(id)
		if r.Status == status && !(o.a.activeFor(id, false) != nil && o.a.activeFor(id, false).running()) {
			return r
		}
		if r.Status != store.RunRunning && r.Status != store.RunWaiting && r.Status != status {
			t.Fatalf("実行が %s で終わりました(期待は %s): %s\n%s", r.Status, status, r.Error, o.log(id))
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("実行が %s になりません", status)
	return nil
}

// log は実行の記録を、失敗の説明に使える形にする。
func (o *operationEnv) log(id string) string {
	ev, _ := o.a.db.Events(id, 0)
	var b strings.Builder
	for _, e := range ev {
		fmt.Fprintf(&b, "%s %s %s %s\n", e.Step, e.Kind, e.Message, e.Data)
	}
	return b.String()
}

func (o *operationEnv) chatTexts() []string {
	msgs, _ := o.a.db.Chat(0, 100)
	var out []string
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

func (o *operationEnv) noSecretInRecords(t *testing.T, runID, value string) {
	t.Helper()
	ev, _ := o.a.db.Events(runID, 0)
	for _, e := range ev {
		if strings.Contains(fmt.Sprint(e), value) {
			t.Fatalf("実行の記録に秘密情報の値が出ています: %+v", e)
		}
	}
	for _, m := range o.chatTexts() {
		if strings.Contains(m, value) {
			t.Fatalf("チャットに秘密情報の値が出ています: %s", m)
		}
	}
}

// applyScenario は要件にある運用の例: ログインし、条件を設定して検索し、詳細ページの PDF を 1 つずつ読んで、
// 当てはまる案件にはテンプレートと PDF から応募文を作って送る。所定の数に達したらやめ、結果をチャット画面に報告する。
func applyScenario(site, applySelector string, max int) string {
	return fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/login"}},
		{"id": "user", "op": "browser.type", "args": {"selector": "#user", "text": "alice"}},
		{"id": "pass", "op": "browser.type", "args": {"selector": "#pass", "secret": {"origin": "%[1]s", "name": "password"}}},
		{"id": "login", "op": "browser.click", "args": {"selector": "#login"}},
		{"id": "q", "op": "browser.type", "args": {"selector": "#q", "text": "Go エンジニア"}},
		{"id": "area", "op": "browser.select", "args": {"selector": "#area", "value": "tokyo"}},
		{"id": "find", "op": "browser.press", "args": {"selector": "#q", "key": "Enter"}},
		{"id": "links", "op": "browser.links", "args": {"selector": "#results a.item"}, "as": "urls"},
		{"id": "tpl", "op": "artifact.read", "args": {"name": "template.txt"}, "as": "template"},
		{"id": "init", "set": {"sent": "0", "applied": "[]"}},
		{"id": "each", "for": "u", "in": "$urls", "do": [
			{"id": "enough", "if": "$sent >= %[3]d", "then": [{"id": "stop", "break": true}]},
			{"id": "detail", "op": "browser.open", "args": {"origins": ["%[1]s"]}, "with": {"url": "$u"}},
			{"id": "title", "op": "browser.text", "args": {"selector": "h1"}, "as": "title"},
			{"id": "dl", "op": "browser.download", "args": {"selector": "#pdf"}, "as": "file"},
			{"id": "pdf", "op": "pdf.text", "with": {"path": "$file"}, "as": "pages"},
			{"id": "judge", "op": "llm.chat", "args": {"model": "fake/judge",
				"schema": {"type": "object", "properties": {"ok": {"type": "boolean"}, "reason": {"type": "string"}}, "required": ["ok", "reason"]}},
				"with": {"prompt": "\"リモートで働ける案件か判断してください。\\n\" + ($pages | join(\"\\n\"))"}, "as": "j"},
			{"id": "match", "if": "$j.ok", "then": [
				{"id": "write", "op": "llm.chat", "args": {"model": "fake/writer"},
					"with": {"prompt": "$template + \"\\n\" + ($pages | join(\"\\n\"))"}, "as": "body"},
				{"id": "fill", "op": "browser.type", "args": {"selector": "#body"}, "with": {"text": "$body"}},
				{"id": "send", "op": "browser.click", "args": {"selector": "%[2]s"}, "limit": {"max": 10, "per": "day"}},
				{"id": "count", "set": {"sent": "$sent + 1", "applied": "$applied + [$title]"}}
			]}
		]},
		{"id": "report", "op": "chat.send", "with": {"text": "\"応募しました(\\($sent) 件): \" + ($applied | join(\"、\"))"}}
	], "output": "$applied"}`, site, applySelector, max)
}

func TestOperationLoginSearchAndApply(t *testing.T) {
	o := openOperation(t)
	site := o.portal.URL
	if err := o.a.SetSecret(site, "password", "s3cret"); err != nil {
		t.Fatal(err)
	}
	o.a.db.ArtifactSave("template.txt", []byte("以下の募集要項に合わせて応募文を書いてください。"), "")

	run, rep := o.run(t, "案件への応募", applyScenario(site, "#apply", 2), store.RunSucceeded)

	if ds := testutil.Dests(rep); !slices.Equal(ds, []string{site, "llm:fake"}) {
		t.Fatalf("承認に出る送り先: %v", ds)
	}
	var out []string
	json.Unmarshal(run.Output, &out)
	if !slices.Equal(out, []string{"案件 1", "案件 3"}) {
		t.Fatalf("出力: %s\n%s", run.Output, o.log(run.ID))
	}
	applied := o.portal.appliedTo()
	if len(applied) != 2 || len(applied["1"]) != 1 || len(applied["3"]) != 1 || !strings.HasPrefix(applied["1"][0], "はじめまして") {
		t.Fatalf("サイトが受け取った応募: %v", applied)
	}
	if q := o.portal.queries; !slices.Equal(q, []string{"Go エンジニア/tokyo"}) {
		t.Fatalf("検索の条件: %v", q)
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool { return strings.Contains(s, "応募しました(2 件): 案件 1、案件 3") }) {
		t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
	}
	o.noSecretInRecords(t, run.ID, "s3cret")
}

// 毎日の監視: 価格を読み、前回の値をデータストアから読んで比べ、変わっていれば Jev に重要かを判定させて、重要なら報告する。
func TestOperationPriceWatchWithStoreAndJev(t *testing.T) {
	o := openOperation(t)
	o.jev.Set("important", map[string]any{"noul": 0.9})
	sc := fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/price"}},
		{"id": "read", "op": "browser.text", "args": {"selector": "#price"}, "as": "raw"},
		{"id": "num", "set": {"price": "$raw | tonumber"}},
		{"id": "last", "op": "store.get", "args": {"key": "last_price"}, "as": "last"},
		{"id": "changed", "if": "$last != null and $last != $price", "then": [
			{"id": "judge", "op": "jev.judge", "args": {"questions": {"important": {"type": "noul", "instructions": "利用者に知らせるべき大きな変化か"}}},
				"with": {"state": "{before: $last, after: $price}"}, "as": "j"},
			{"id": "tell", "if": "$j.important.noul > 0.5", "then": [
				{"id": "report", "op": "chat.send", "with": {"text": "\"価格が \\($last) 円から \\($price) 円に変わりました\""}}
			]}
		]},
		{"id": "save", "op": "store.set", "args": {"key": "last_price"}, "with": {"value": "$price"}}
	], "output": "$price"}`, o.portal.URL)
	res, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: "価格の監視", Scenario: json.RawMessage(sc),
		Triggers: []Trigger{{Type: TriggerSchedule, Cron: "0 9 * * *"}}})
	if err != nil {
		t.Fatal(err)
	}
	runOnce := func() {
		t.Helper()
		r, err := o.a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
		if err != nil {
			t.Fatal(err)
		}
		o.wait(t, r.ID, store.RunSucceeded)
	}
	runOnce() // 1 回目は覚えるだけ
	if len(o.jev.Requests()) != 0 {
		t.Fatal("前回の値がないのに Jev に聞いた")
	}
	runOnce() // 変わっていなければ何もしない
	o.portal.mu.Lock()
	o.portal.price = 1500
	o.portal.mu.Unlock()
	runOnce()
	if n := len(o.jev.Requests()); n != 1 {
		t.Fatalf("Jev への問い合わせ: %d 回", n)
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
		return strings.Contains(s, "価格が 1000 円から 1500 円に変わりました")
	}) {
		t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
	}
	if v, _, _ := o.a.db.StoreGet("last_price"); v != 1500.0 {
		t.Fatalf("データストアの値: %v", v)
	}
}

// 監視フォルダに置かれた PDF を要約してアーティファクトに保存し、報告する。スケジューラーが自分で拾う。
func TestOperationFolderPDFSummary(t *testing.T) {
	o := openOperation(t)
	folder := t.TempDir()
	sc := `{"steps": [
		{"id": "pdf", "op": "pdf.text", "with": {"path": "$trigger.file // error(\"監視フォルダに置かれたファイルがありません\")"}, "as": "pages"},
		{"id": "sum", "op": "llm.chat", "args": {"model": "fake/summary"}, "with": {"prompt": "\"要約してください\\n\" + ($pages | join(\"\\n\"))"}, "as": "summary"},
		{"id": "name", "set": {"out": "\"summary/\" + $trigger.name + \".txt\""}},
		{"id": "save", "op": "artifact.save", "with": {"name": "$out", "content": "$summary"}},
		{"id": "report", "op": "chat.send", "with": {"text": "\"要約を \\($out) に保存しました\""}}
	]}`
	res, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: "届いた PDF の要約", Scenario: json.RawMessage(sc),
		Triggers: []Trigger{{Type: TriggerFolder, Folder: folder, Pattern: "*.pdf"}}})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(folder, "invoice.pdf"), testutil.PDF("募集要項 請求書 12 月分", "合計 3,000 円"), 0o600)
	os.WriteFile(filepath.Join(folder, "メモ.txt"), []byte("PDF ではないファイルは渡さない"), 0o600)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := o.a.ReadArtifact("summary/invoice.pdf.txt"); err == nil {
			if !strings.Contains(string(b), "請求書 12 月分") {
				t.Fatalf("要約: %s", b)
			}
			runs, _ := o.a.db.Runs(res.Task.ID, 10)
			if len(runs) != 1 {
				t.Fatalf("実行の数: %d", len(runs))
			}
			o.wait(t, runs[0].ID, store.RunSucceeded)
			if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
				return strings.Contains(s, "要約を summary/invoice.pdf.txt に保存しました")
			}) {
				t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("監視フォルダの PDF が処理されません")
}

// サイトのボタンが変わって応募の途中で失敗したとき: 調査して報告し、利用者が「修正」を選ぶと、
// AI が直したバージョンで止まった所から続ける。すでに送った応募は二重に送らない。
func TestOperationFailureFixAndResume(t *testing.T) {
	o := openOperation(t)
	site := o.portal.URL
	o.a.SetSecret(site, "password", "s3cret")
	o.a.db.ArtifactSave("template.txt", []byte("応募文のテンプレート"), "")
	// 1 件目は送れるが、2 件目の前に送るステップのセレクタが壊れているシナリオにするため、
	// 案件 1 の応募を送ったあとに #apply を探す送り方を、2 件目から #apply-now に変えたものにする。
	broken := strings.Replace(applyScenario(site, "#apply", 2),
		`{"id": "send", "op": "browser.click", "args": {"selector": "#apply"}, "limit": {"max": 10, "per": "day"}},`,
		`{"id": "send", "op": "browser.click", "args": {"selector": "#apply"}, "limit": {"max": 10, "per": "day"}},
				{"id": "next", "if": "$sent >= 0", "then": [{"id": "confirm", "op": "browser.click", "args": {"selector": "#done-ok"}}]},`, 1)

	// 調査セッションとコーディネーターの答え(調べた結果と、利用者への問いかけ)。
	o.llm.Push(fakeai.Reply{Text: "記録を読みました"})
	o.llm.Push(fakeai.Reply{Text: `{"cause": "応募後の確認ボタン #done-ok がページにない", "confidence": "高", "fix": "ステップ next を消す"}`})
	o.llm.Push(fakeai.Reply{Text: "応募のあとに押すボタンがページにありません。そのステップを消せば続けられます。直しますか?"})

	res, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: "案件への応募", Scenario: json.RawMessage(broken), Triggers: []Trigger{}})
	if err != nil {
		t.Fatal(err)
	}
	run, _ := o.a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	o.wait(t, run.ID, store.RunFailed)
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := o.a.db.Chat(0, 100)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == store.CardFailure
	})
	if applied := o.portal.appliedTo(); len(applied["1"]) != 1 {
		t.Fatalf("止まる前の応募: %v", applied)
	}

	// 「修正」: コーディネーターがタスクを直す(承認の要らない変更なので、すぐそのバージョンで続く)。
	fixed := applyScenario(site, "#apply", 2)
	args, _ := json.Marshal(UpdateTaskArgs{ID: res.Task.ID, TaskSpec: TaskSpec{Title: "案件への応募", Scenario: json.RawMessage(fixed), Triggers: []Trigger{}}})
	o.llm.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "1", Name: "load_tools", Args: json.RawMessage(`{"names": ["update_task"]}`)}}})
	o.llm.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "2", Name: "update_task", Args: args}}})
	o.llm.Push(fakeai.Reply{Text: "直しました。止まった所から続けます。"})
	if err := o.a.DecideFailure(run.ID, FailureFix); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "直したバージョンで続かない", func() bool {
		r, _ := o.a.db.Run(run.ID)
		return r.Status != store.RunFailed
	})

	r := o.wait(t, run.ID, store.RunSucceeded)
	if r.Version != 2 {
		t.Fatalf("直したバージョンで続いていない: %d", r.Version)
	}
	applied := o.portal.appliedTo()
	if len(applied) != 2 || len(applied["1"]) != 1 || len(applied["3"]) != 1 {
		t.Fatalf("応募が二重に送られたか、足りない: %v", applied)
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool { return strings.Contains(s, "応募しました(2 件)") }) {
		t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
	}
}

// チャットで頼むと、コーディネーターがタスクを登録して承認を求め、承認すると動いて報告する。
func TestOperationChatToApprovedTask(t *testing.T) {
	o := openOperation(t)
	// コーディネーターは、コメントを書かせるモデルをモデルの一覧から選ぶ。
	sc := fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/price"}},
		{"id": "read", "op": "browser.text", "args": {"selector": "#price"}, "as": "raw"},
		{"id": "comment", "op": "llm.chat", "args": {"model": "fake/writer"}, "with": {"prompt": "\"価格 \\($raw) 円に一言\""}, "as": "c"},
		{"id": "report", "op": "chat.send", "with": {"text": "\"今日の価格は \\($raw) 円です。\\($c)\""}}
	]}`, o.portal.URL)
	o.say(t, "毎朝 9 時に価格を教えて。一言コメントも付けて",
		load("1", "list_models", "add_task"),
		call("2", "list_models", map[string]any{"query": "writer"}),
		call("3", "add_task", map[string]any{"title": "価格の報告", "description": "毎朝価格を報告する", "scenario": json.RawMessage(sc),
			"triggers": []Trigger{{Type: TriggerSchedule, Cron: "0 9 * * *"}}}),
		fakeai.Reply{Text: "毎朝 9 時に価格を報告するタスクを登録しました。承認をお願いします。"})
	if got := o.toolResult(t, "2"); !strings.Contains(got, `"fake/writer"`) || strings.Contains(got, "judge") || strings.Contains(got, "typesafe") {
		t.Errorf("モデルの一覧: %s", got)
	}
	var card *store.ChatMessage
	waitFor(t, "承認カードが出ない", func() bool {
		msgs, _ := o.a.db.Chat(0, 100)
		for _, m := range msgs {
			if m.CardKind == store.CardApproval {
				card = m
			}
		}
		return card != nil
	})
	tasks, _ := o.a.TaskRows()
	if len(tasks) != 1 || !tasks[0].Pending {
		t.Fatalf("承認待ちのタスク: %+v", tasks)
	}
	if _, err := o.a.StartTask(tasks[0].ID, RunTrigger{Type: TriggerManual}, ""); err == nil {
		t.Fatal("承認待ちのタスクが動く")
	}
	if err := o.a.Decide(card.CardRef, DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	run, err := o.a.StartTask(tasks[0].ID, RunTrigger{Type: TriggerManual}, "")
	if err != nil {
		t.Fatal(err)
	}
	o.wait(t, run.ID, store.RunSucceeded)
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
		return strings.Contains(s, "今日の価格は 1000 円です。はじめまして")
	}) {
		t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
	}
	if rows, _ := o.a.TaskRows(); rows[0].NextRun == nil {
		t.Fatal("承認したタスクに次の実行の予定がない")
	}
}

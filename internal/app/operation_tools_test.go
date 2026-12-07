package app

// 運用を想定したシナリオの続き。応募のシナリオで使わなかった操作を、経費精算・チケットの見張り・申請の承認待ちの
// 現実的なタスクの中で使い、よくある失敗(秘密情報の未登録、許していないサイト、LLM や Jev の障害など)も通しで確かめる。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/macrat/agentic-andy/internal/testutil"
)

// office は社内のサイト。請求書の一覧と詳細(PDF)、経費の申請(ファイルの添付)、申請の審査状況のページがある。
type office struct {
	*httptest.Server
	mu         sync.Mutex
	uploads    []string // 経費の申請で受け取ったファイルの中身
	broken     string   // PDF のつもりで HTML が落ちてくる請求書の番号
	approveAt  int      // 審査状況を何回見たら「承認」になるか(0 なら承認しない)
	timesheets []string // 提出された勤怠(月と備考)
	polls      int
}

func newOffice(t *testing.T) *office {
	o := &office{approveAt: 2}
	help := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "help") }))
	t.Cleanup(help.Close)
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><html><head><title>社内</title></head><body>%s</body></html>", body)
	}
	mux.HandleFunc("GET /invoices", func(w http.ResponseWriter, r *http.Request) {
		var b strings.Builder
		b.WriteString(`<table>`)
		for _, inv := range [][2]string{{"12", "12月 交通費"}, {"13", "12月 書籍代"}} {
			fmt.Fprintf(&b, `<tr class="inv" data-id="%s"><td class="name">%s</td><td><a class="open" href="/invoices/%[1]s">詳細</a></td></tr>`, inv[0], inv[1])
		}
		// 別のオリジンにあるヘルプへのリンク。
		fmt.Fprintf(&b, `</table><a id="help" href="%s/help">ヘルプ</a>`, help.URL)
		page(w, b.String())
	})
	mux.HandleFunc("GET /invoices/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		id, isPDF := strings.CutSuffix(name, ".pdf")
		if !isPDF {
			page(w, fmt.Sprintf(`<h1>請求書 %[1]s</h1><a id="pdf" href="/invoices/%[1]s.pdf">PDF</a>`, id))
			return
		}
		// どの請求書も同じファイル名で落ちてくる。
		w.Header().Set("Content-Disposition", "attachment; filename=invoice.pdf")
		o.mu.Lock()
		broken := o.broken == id
		o.mu.Unlock()
		if broken {
			page(w, "メンテナンス中")
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(testutil.PDF("請求書 "+id, "金額 1,200 円"))
	})
	mux.HandleFunc("GET /expense", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<form method="post" action="/expense" enctype="multipart/form-data"><input type="file" id="file" name="file"><button id="submit">申請</button></form>`)
	})
	mux.HandleFunc("POST /expense", func(w http.ResponseWriter, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "ファイルがありません", http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(f)
		o.mu.Lock()
		o.uploads = append(o.uploads, string(b))
		n := len(o.uploads)
		o.mu.Unlock()
		// 受付番号は少し遅れて表示される。
		page(w, fmt.Sprintf(`<p>受け付けています…</p><script>setTimeout(() => { const p = document.createElement("p"); p.id = "receipt"; p.textContent = "E-%03d"; document.body.append(p) }, 300)</script>`, n))
	})
	mux.HandleFunc("GET /status/{n}", func(w http.ResponseWriter, r *http.Request) {
		o.mu.Lock()
		o.polls++
		st := "審査中"
		if o.approveAt > 0 && o.polls >= o.approveAt {
			st = "承認"
		}
		o.mu.Unlock()
		page(w, fmt.Sprintf(`<p>申請 %s: <span id="status">%s</span></p>`, r.PathValue("n"), st))
	})
	mux.HandleFunc("GET /portal", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<style>#menu ul { display: none } #menu:hover ul { display: block }</style>
			<div id="menu">メニュー<ul><li><a href="/timesheet?month=11">勤怠</a></li></ul></div>`)
	})
	mux.HandleFunc("GET /timesheet", func(w http.ResponseWriter, r *http.Request) {
		month := r.URL.Query().Get("month")
		var rows strings.Builder
		for d, h := range map[string][]int{"11": {8, 8}, "12": {8, 9, 7}}[month] {
			fmt.Fprintf(&rows, `<tr><td>%s/%d</td><td>%d</td></tr>`, month, d+1, h)
		}
		// 表は読み込み中の表示のあとに出る。月を変えると、その月のページを開き直す。提出の前に確認のダイアログが出る。
		page(w, fmt.Sprintf(`<p id="loading">読み込み中</p>
			<select id="month" onchange="location = '/timesheet?month=' + this.value">
				<option value="11" %[1]s>2026年11月</option><option value="12" %[2]s>2026年12月</option></select>
			<table id="days" hidden><tr><th>日付</th><th>時間</th></tr>%[3]s</table>
			<script>setTimeout(() => { document.getElementById("loading").remove(); document.getElementById("days").hidden = false }, 300)</script>
			<form method="post" action="/timesheet" onsubmit="return confirm('%[4]s月分を提出しますか?')">
				<input type="hidden" name="month" value="%[4]s"><input id="remark" name="remark" value="下書き">
				<label><input type="checkbox" name="ok" style="display: none">内容を確認しました</label>
				<button id="submit">提出</button></form>`,
			map[bool]string{true: "selected"}[month == "11"], map[bool]string{true: "selected"}[month == "12"], rows.String(), month))
	})
	mux.HandleFunc("POST /timesheet", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("ok") != "on" {
			http.Error(w, "確認にチェックしてください", http.StatusBadRequest)
			return
		}
		o.mu.Lock()
		o.timesheets = append(o.timesheets, r.FormValue("month")+": "+r.FormValue("remark"))
		o.mu.Unlock()
		http.Redirect(w, r, "/timesheet/done", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /timesheet/done", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<p id="status">提出済み</p>`)
	})
	o.Server = httptest.NewServer(mux)
	t.Cleanup(o.Close)
	return o
}

// 月末の経費精算: 請求書の一覧から詳細を開いて PDF を落とし、ページの画像を LLM に読ませて金額を出し、
// CSV にまとめて経費のサイトに添付して申請する。受付番号の画面を証拠として残し、落とした PDF は消して報告する。
func TestOperationExpenseReport(t *testing.T) {
	o := openOperation(t)
	site := newOffice(t)
	o.llm.Answer("reader", func(r fakeai.Request) fakeai.Reply {
		if r.Images == 0 {
			return fakeai.Reply{Text: `{"amount": 0}`}
		}
		return fakeai.Reply{Text: `{"amount": 1200}`}
	})
	sc := fmt.Sprintf(`{
		"functions": {
			"amount": {"params": ["file"], "steps": [
				{"id": "img", "op": "pdf.images", "with": {"path": "$file"}, "as": "pages"},
				{"id": "read", "op": "llm.chat", "args": {"model": "fake/reader",
					"schema": {"type": "object", "properties": {"amount": {"type": "number"}}, "required": ["amount"]}},
					"with": {"prompt": "\"請求書の合計金額を読んでください\"", "images": "$pages"}, "as": "r"},
				{"id": "ret", "return": "$r.amount"}
			]}
		},
		"steps": [
			{"id": "list", "op": "browser.open", "args": {"url": "%[1]s/invoices"}},
			{"id": "invs", "op": "browser.items", "args": {"selector": ".inv", "fields": {"name": ".name", "id": {"selector": "", "attr": "data-id"}}}, "as": "invs"},
			{"id": "init", "set": {"rows": "[]"}},
			{"id": "each", "for": "inv", "in": "$invs", "do": [
				{"id": "open", "op": "browser.click", "with": {"selector": "\"tr[data-id='\\($inv.id)'] a.open\""}},
				{"id": "dl", "op": "browser.download", "args": {"selector": "#pdf"}, "as": "file"},
				{"id": "back", "op": "browser.back"},
				{"id": "amt", "call": "amount", "with": {"file": "$file"}, "as": "yen"},
				{"id": "row", "set": {"rows": "$rows + [\"\\($inv.name),\\($yen)\"]"}}
			]},
			{"id": "csv", "op": "file.write", "with": {"path": "\"expense.csv\"", "content": "(\"品目,金額\" + \"\\n\" + ($rows | join(\"\\n\")))"}},
			{"id": "pdfs", "op": "file.list", "args": {"pattern": "downloads/*.pdf"}, "as": "pdfs"},
			{"id": "check", "op": "file.read", "args": {"path": "expense.csv"}, "as": "written"},
			{"id": "lines", "op": "csv.read", "args": {"path": "expense.csv"}, "as": "lines"},
			{"id": "same", "if": "($lines | length) != ($invs | length) or ($lines | any(.[\"金額\"] == \"0\"))", "then": [
				{"id": "wrong", "fail": "\"書いた CSV が請求書と合いません\""}
			]},
			{"id": "form", "op": "browser.open", "args": {"url": "%[1]s/expense"}},
			{"id": "attach", "op": "browser.upload", "args": {"selector": "#file", "path": "expense.csv"}},
			{"id": "submit", "op": "browser.click", "args": {"selector": "#submit"}, "limit": {"max": 1, "per": "day"}},
			{"id": "ready", "op": "browser.wait", "args": {"selector": "#receipt"}},
			{"id": "no", "op": "browser.text", "args": {"selector": "#receipt"}, "as": "no"},
			{"id": "where", "op": "browser.url", "as": "page"},
			{"id": "shot", "op": "browser.screenshot", "args": {"path": "receipt.png"}, "as": "shot"},
			{"id": "keep", "op": "artifact.save", "with": {"name": "\"expense/\\($no).png\"", "path": "$shot"}},
			{"id": "keepcsv", "op": "artifact.save", "with": {"name": "\"expense/\\($no).csv\"", "content": "$written"}},
			{"id": "clean", "for": "f", "in": "$pdfs", "do": [{"id": "rm", "op": "file.delete", "with": {"path": "$f"}}]},
			{"id": "kept", "op": "artifact.list", "args": {"prefix": "expense/"}, "as": "kept"},
			{"id": "report", "op": "chat.send", "with": {"text": "\"経費を申請しました(受付 \\($no)、\\($rows | length) 件)。控え: \" + ($kept | map(.name) | join(\"、\"))"}}
		],
		"output": "{no: $no, page: $page.url, pdfs: $pdfs}"
	}`, site.URL)
	run, rep := o.run(t, "月末の経費精算", sc, store.RunSucceeded)

	if ds := testutil.Dests(rep); !slices.Equal(ds, []string{"artifact", site.URL, "llm:fake"}) {
		t.Fatalf("承認に出る送り先: %v", ds)
	}
	var out struct {
		No, Page string
		PDFs     []string
	}
	json.Unmarshal(run.Output, &out)
	if out.No != "E-001" || out.Page != site.URL+"/expense" || !slices.Equal(out.PDFs, []string{"downloads/invoice (2).pdf", "downloads/invoice.pdf"}) {
		t.Fatalf("出力: %s", run.Output)
	}
	if len(site.uploads) != 1 || site.uploads[0] != "品目,金額\n12月 交通費,1200\n12月 書籍代,1200" {
		t.Fatalf("サイトが受け取った CSV: %q", site.uploads)
	}
	for _, name := range []string{"expense/E-001.png", "expense/E-001.csv"} {
		if _, err := o.a.ReadArtifact(name); err != nil {
			t.Fatalf("控え %s が残っていません: %v", name, err)
		}
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
		return strings.Contains(s, "経費を申請しました(受付 E-001、2 件)。控え: expense/E-001.csv、expense/E-001.png")
	}) {
		t.Fatalf("チャットへの報告がない: %q\n%s", o.chatTexts(), o.log(run.ID))
	}
	// 同じ日にもう一度動かすと、申請の送信は上限で止まり、二重に申請しない。
	again, err := o.a.StartTask(run.TaskID, RunTrigger{Type: TriggerManual}, "")
	if err != nil {
		t.Fatal(err)
	}
	r := o.wait(t, again.ID, store.RunFailed)
	if r.ErrorStep != "submit" || !strings.Contains(r.Error, "上限") || len(site.uploads) != 1 {
		t.Fatalf("2 回目: %s %s %d", r.ErrorStep, r.Error, len(site.uploads))
	}
}

// trackerServer はチケット管理の MCP サーバー(HTTP、トークンで認証)。
type trackerServer struct {
	*httptest.Server
	mu       sync.Mutex
	issues   []issue
	comments map[int][]string
}

type issue struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

func newTracker(t *testing.T, token string) *trackerServer {
	tr := &trackerServer{comments: map[int][]string{}, issues: []issue{
		{1, "ログインできない", "open"}, {2, "請求書の金額が違う", "open"}, {3, "ロゴを変えたい", "closed"},
	}}
	s := sdk.NewServer(&sdk.Implementation{Name: "tracker", Version: "1"}, nil)
	type searchIn struct {
		Status string `json:"status"`
	}
	type searchOut struct {
		Issues []issue `json:"issues"`
	}
	sdk.AddTool(s, &sdk.Tool{Name: "search_issues", Description: "状態でチケットを探す"},
		func(ctx context.Context, req *sdk.CallToolRequest, in searchIn) (*sdk.CallToolResult, searchOut, error) {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			out := searchOut{Issues: []issue{}}
			for _, is := range tr.issues {
				if is.Status == in.Status {
					out.Issues = append(out.Issues, is)
				}
			}
			return nil, out, nil
		})
	type commentIn struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	}
	sdk.AddTool(s, &sdk.Tool{Name: "add_comment", Description: "チケットにコメントする"},
		func(ctx context.Context, req *sdk.CallToolRequest, in commentIn) (*sdk.CallToolResult, struct {
			OK bool `json:"ok"`
		}, error) {
			tr.mu.Lock()
			defer tr.mu.Unlock()
			if !slices.ContainsFunc(tr.issues, func(is issue) bool { return is.ID == in.ID }) {
				return nil, struct {
					OK bool `json:"ok"`
				}{}, errors.New("そのチケットはありません")
			}
			tr.comments[in.ID] = append(tr.comments[in.ID], in.Text)
			return nil, struct {
				OK bool `json:"ok"`
			}{true}, nil
		})
	h := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil)
	tr.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(tr.Close)
	return tr
}

// trackerScenario は、毎朝チケット管理の未対応のチケットを見て、新しいものだけ LLM に優先度を付けさせてコメントし、
// 知らせたチケットをデータストアに覚える。閉じたチケットは忘れる。
func trackerScenario(url string) string {
	return fmt.Sprintf(`{
		"mcp": {"tracker": {"url": "%s/mcp", "secret": "token"}},
		"steps": [
			{"id": "tools", "op": "mcp.tools", "args": {"server": "tracker"}, "as": "tools"},
			{"id": "need", "if": "$tools | map(.name) | index(\"add_comment\") == null", "then": [
				{"id": "nocomment", "fail": "\"チケット管理にコメントのツールがありません\""}
			]},
			{"id": "find", "op": "mcp.call", "args": {"server": "tracker", "tool": "search_issues", "schema": {"type": "object", "required": ["issues"],
				"properties": {"issues": {"type": "array", "items": {"type": "object", "required": ["id", "title", "status"],
					"properties": {"id": {"type": "integer"}, "title": {"type": "string"}, "status": {"type": "string"}}}}}}},
				"with": {"arguments": "{status: \"open\"}"}, "as": "res"},
			{"id": "known", "op": "store.list", "args": {"prefix": "tracker/"}, "as": "keys"},
			{"id": "init", "set": {"told": "[]"}},
			{"id": "each", "for": "is", "in": "$res.issues", "do": [
				{"id": "fresh", "if": "$keys | any(. == \"tracker/\\($is.id)\") | not", "then": [
					{"id": "triage", "op": "llm.chat", "args": {"model": "fake/triage",
						"schema": {"type": "object", "properties": {"priority": {"enum": ["高", "中", "低"]}}, "required": ["priority"]}},
						"with": {"prompt": "\"チケットの優先度を決めてください: \" + $is.title"}, "as": "t"},
					{"id": "comment", "op": "mcp.call", "args": {"server": "tracker", "tool": "add_comment"},
						"with": {"arguments": "{id: $is.id, text: \"優先度: \\($t.priority)\"}"}},
					{"id": "mark", "op": "store.set", "with": {"key": "\"tracker/\\($is.id)\"", "value": "$t.priority"}},
					{"id": "add", "set": {"told": "$told + [\"#\\($is.id) \\($is.title)(\\($t.priority))\"]"}}
				]}
			]},
			{"id": "forget", "for": "k", "in": "$keys", "do": [
				{"id": "closed", "if": "[$res.issues[] | \"tracker/\\(.id)\"] | index($k) == null", "then": [
					{"id": "drop", "op": "store.delete", "with": {"key": "$k"}}
				]}
			]},
			{"id": "tell", "if": "$told | length > 0", "then": [
				{"id": "report", "op": "chat.send", "with": {"text": "\"新しいチケット: \" + ($told | join(\"、\"))"}}
			]}
		],
		"output": "$told"
	}`, url)
}

func TestOperationTrackerWithMCP(t *testing.T) {
	o := openOperation(t)
	tr := newTracker(t, "tk-123")
	if err := o.a.SetSecret(tr.URL, "token", "tk-123"); err != nil {
		t.Fatal(err)
	}
	o.llm.Answer("triage", func(r fakeai.Request) fakeai.Reply {
		if strings.Contains(r.Text, "ログイン") {
			return fakeai.Reply{Text: `{"priority": "高"}`}
		}
		return fakeai.Reply{Text: `{"priority": "中"}`}
	})
	// 前に知らせて、もう閉じたチケットの記録。
	o.a.db.StoreSet("tracker/3", "低")
	sc := trackerScenario(tr.URL)
	run, rep := o.run(t, "チケットの見張り", sc, store.RunSucceeded)
	if ds := testutil.Dests(rep); !slices.Equal(ds, []string{"llm:fake", "mcp:tracker", "store"}) {
		t.Fatalf("承認に出る送り先: %v", ds)
	}
	var told []string
	json.Unmarshal(run.Output, &told)
	if !slices.Equal(told, []string{"#1 ログインできない(高)", "#2 請求書の金額が違う(中)"}) {
		t.Fatalf("出力: %s\n%s", run.Output, o.log(run.ID))
	}
	if c := tr.comments; len(c[1]) != 1 || c[1][0] != "優先度: 高" || len(c[2]) != 1 {
		t.Fatalf("コメント: %v", c)
	}
	keys, _ := o.a.db.StoreList("tracker/")
	if !slices.Equal(keys, []string{"tracker/1", "tracker/2"}) {
		t.Fatalf("覚えたチケット: %v", keys)
	}
	o.noSecretInRecords(t, run.ID, "tk-123")

	// 次の日: 新しいチケットがなければコメントも報告もしない。
	before := len(o.chatTexts())
	run2, _ := o.run(t, "チケットの見張り(次の日)", sc, store.RunSucceeded)
	if string(run2.Output) != "[]" || len(tr.comments[1]) != 1 || len(o.chatTexts()) != before {
		t.Fatalf("2 回目に何かした: %s %v", run2.Output, tr.comments)
	}
}

// 申請を出して、審査が終わるまで間を空けて状況を見に行く。審査が終わらなければ失敗として知らせる。
func requestScenario(site string, tries int) string {
	return fmt.Sprintf(`{
		"functions": {
			"status": {"params": ["n"], "steps": [
				{"id": "look", "op": "browser.open", "args": {"origins": ["%[1]s"]}, "with": {"url": "\"%[1]s/status/\\($n)\""}},
				{"id": "st", "op": "browser.text", "args": {"selector": "#status"}, "as": "st"},
				{"id": "ret", "return": "$st"}
			]}
		},
		"steps": [
			{"id": "first", "call": "status", "with": {"n": "\"A-1\""}, "as": "st"},
			{"id": "init", "set": {"tries": "1"}},
			{"id": "poll", "while": "$st == \"審査中\" and $tries < %[2]d", "do": [
				{"id": "nap", "op": "time.sleep", "args": {"seconds": 1}},
				{"id": "again", "call": "status", "with": {"n": "\"A-1\""}, "as": "st"},
				{"id": "count", "set": {"tries": "$tries + 1"}}
			]},
			{"id": "late", "if": "$st != \"承認\"", "then": [{"id": "giveup", "fail": "\"\\($tries) 回見ても審査が終わりません\""}]},
			{"id": "report", "op": "chat.send", "with": {"text": "\"申請 A-1 が承認されました\""}}
		],
		"output": "$tries"
	}`, site, tries)
}

func TestOperationWaitForApproval(t *testing.T) {
	o := openOperation(t)
	site := newOffice(t)
	run, _ := o.run(t, "申請の承認待ち", requestScenario(site.URL, 5), store.RunSucceeded)
	if string(run.Output) != "2" || !slices.ContainsFunc(o.chatTexts(), func(s string) bool { return strings.Contains(s, "申請 A-1 が承認されました") }) {
		t.Fatalf("出力: %s %q\n%s", run.Output, o.chatTexts(), o.log(run.ID))
	}

	// 審査が終わらないときは、決めた回数で諦めて失敗として知らせる。
	site.mu.Lock()
	site.approveAt, site.polls = 0, 0
	site.mu.Unlock()
	run, _ = o.run(t, "申請の承認待ち(終わらない)", requestScenario(site.URL, 3), store.RunFailed)
	if run.ErrorStep != "giveup" || run.Error != "3 回見ても審査が終わりません" {
		t.Fatalf("失敗: %s %s", run.ErrorStep, run.Error)
	}
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := o.a.db.Chat(0, 100)
		return slices.ContainsFunc(msgs, func(m *store.ChatMessage) bool { return m.CardKind == store.CardFailure && m.CardRef == run.ID })
	})
}

// よくある失敗が、どのステップで何が起きたかわかる形で止まり、失敗カードになる。
func TestOperationFailures(t *testing.T) {
	o := openOperation(t)
	site := newOffice(t)
	tr := newTracker(t, "tk-123")
	o.a.SetSecret(tr.URL, "token", "wrong")
	o.llm.Answer("down", func(fakeai.Request) fakeai.Reply { return fakeai.Reply{Status: 500, Text: "サーバーの障害"} })
	o.llm.Answer("chatty", func(fakeai.Request) fakeai.Reply { return fakeai.Reply{Text: "はい、承知しました!"} })
	s, _ := o.a.Settings()
	s.Connections = append(s.Connections, engine.Connection{Name: "jev-old", Provider: "typesafe", BaseURL: s.Connections[1].BaseURL})
	o.a.SaveSettings(s)
	o.a.SetConnectionKey("jev-old", "expired")
	site.mu.Lock()
	site.broken = "13"
	site.mu.Unlock()

	for _, c := range []struct {
		name, scenario, step, err string
	}{
		{"秘密情報が登録されていない", fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/expense"}},
			{"id": "pass", "op": "browser.type", "args": {"selector": "#file", "secret": {"origin": "%[1]s", "name": "password"}}}
		]}`, site.URL), "pass", "password"},
		{"許していないオリジンへのリンクを押した", fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/invoices"}},
			{"id": "help", "op": "browser.click", "args": {"selector": "#help"}}
		]}`, site.URL), "help", "許可していないオリジン"},
		{"PDF のつもりで HTML が落ちてきた", fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/invoices/13"}},
			{"id": "dl", "op": "browser.download", "args": {"selector": "#pdf"}, "as": "file"},
			{"id": "pdf", "op": "pdf.text", "with": {"path": "$file"}}
		]}`, site.URL), "pdf", "PDF"},
		{"LLM のサーバーが落ちている", `{"steps": [
			{"id": "ask", "op": "llm.chat", "args": {"model": "fake/down"}, "with": {"prompt": "\"要約して\""}}
		]}`, "ask", "サーバーの障害"},
		{"LLM が JSON で答えない", `{"steps": [
			{"id": "ask", "op": "llm.chat", "args": {"model": "fake/chatty", "schema": {"type": "object", "properties": {"ok": {"type": "boolean"}}}},
				"with": {"prompt": "\"判断して\""}}
		]}`, "ask", "JSON"},
		{"Jev のキーが古い", `{"steps": [
			{"id": "judge", "op": "jev.judge", "args": {"connection": "jev-old", "questions": {"ok": {"type": "noul", "instructions": "問題ないか"}}},
				"with": {"state": "\"今日の売上\""}}
		]}`, "judge", ""},
		{"MCP サーバーのトークンが違う", trackerScenario(tr.URL), "tools", ""},
		{"アーティファクトがない", `{"steps": [
			{"id": "tpl", "op": "artifact.read", "args": {"name": "templates/missing.txt"}}
		]}`, "tpl", "missing.txt"},
		{"ページの文字から作ったパスが作業フォルダの外を指す", fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/invoices"}},
			{"id": "name", "op": "browser.text", "args": {"selector": ".inv .name"}, "as": "n"},
			{"id": "save", "op": "file.write", "with": {"path": "\"../../\" + $n", "content": "\"x\""}}
		]}`, site.URL), "save", "作業フォルダ"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run, _ := o.run(t, c.name, c.scenario, store.RunFailed)
			if run.ErrorStep != c.step || !strings.Contains(run.Error, c.err) {
				t.Fatalf("止まったステップ %q、エラー %q(期待はステップ %s で %q を含む)\n%s", run.ErrorStep, run.Error, c.step, c.err, o.log(run.ID))
			}
			waitFor(t, "失敗カードが出ない", func() bool {
				msgs, _ := o.a.db.Chat(0, 1000)
				return slices.ContainsFunc(msgs, func(m *store.ChatMessage) bool { return m.CardKind == store.CardFailure && m.CardRef == run.ID })
			})
		})
	}
}

// settle は、コーディネーターが手元の仕事を終えるまで待つ。
func (o *operationEnv) settle(t *testing.T) {
	t.Helper()
	waitFor(t, "コーディネーターが答え終わらない", func() bool {
		o.a.coord.mu.Lock()
		defer o.a.coord.mu.Unlock()
		return !o.a.coord.working && len(o.a.coord.queue) == 0
	})
}

// say は利用者としてチャットに書き、コーディネーターに replies の順で答えさせて、答え終わるまで待つ。
func (o *operationEnv) say(t *testing.T, text string, replies ...fakeai.Reply) {
	t.Helper()
	o.settle(t)
	for _, r := range replies {
		o.llm.Push(r)
	}
	if err := o.a.Chat(text, nil); err != nil {
		t.Fatal(err)
	}
	o.settle(t)
}

// toolResult は、コーディネーターが呼んだツール(呼び出しの ID が id)の結果。
func (o *operationEnv) toolResult(t *testing.T, id string) string {
	t.Helper()
	for _, raw := range slices.Backward(o.llm.Requests()) {
		var req struct {
			Messages []struct {
				Role       string          `json:"role"`
				ToolCallID string          `json:"tool_call_id"`
				Content    json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		json.Unmarshal(raw, &req)
		for _, m := range req.Messages {
			if m.Role == "tool" && m.ToolCallID == id {
				var s string
				if json.Unmarshal(m.Content, &s) != nil {
					s = string(m.Content)
				}
				return s
			}
		}
	}
	t.Fatalf("ツールの呼び出し %s の結果がありません", id)
	return ""
}

func call(id, name string, args any) fakeai.Reply {
	b, _ := json.Marshal(args)
	return fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: id, Name: name, Args: b}}}
}

func load(id string, names ...string) fakeai.Reply {
	return call(id, "load_tools", map[string]any{"names": names})
}

// lastCard は、チャットにある種類 kind のカードのうち最後のものが指すもの。なければ空。
func (o *operationEnv) lastCard(kind string) string {
	msgs, _ := o.a.db.Chat(0, 1000)
	for _, m := range slices.Backward(msgs) {
		if m.CardKind == kind {
			return m.CardRef
		}
	}
	return ""
}

func (o *operationEnv) cardRef(t *testing.T, kind string) string {
	t.Helper()
	ref := o.lastCard(kind)
	if ref == "" {
		t.Fatalf("%s のカードがありません", kind)
	}
	return ref
}

// 利用者がチャットだけで、失敗の原因を聞き、秘密情報を入れて続きから動かし、一度だけの調べものを頼み、
// 待っている実行を止め、要らなくなったタスクを無効にしたり消したりする。コーディネーターのツールを一通り使う。
func TestOperationChatOperations(t *testing.T) {
	o := openOperation(t)
	site := o.portal.URL
	s, _ := o.a.Settings()
	s.Investigator = "fake/investigator"
	o.a.SaveSettings(s)
	o.llm.Answer("investigator", func(fakeai.Request) fakeai.Reply {
		return fakeai.Reply{Text: `{"cause": "秘密情報 password が登録されていない", "confidence": "高", "fix": "利用者に入力を頼む"}`}
	})

	login := fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/login"}},
		{"id": "user", "op": "browser.type", "args": {"selector": "#user", "text": "alice"}},
		{"id": "pass", "op": "browser.type", "args": {"selector": "#pass", "secret": {"origin": "%[1]s", "name": "password"}}},
		{"id": "login", "op": "browser.click", "args": {"selector": "#login"}},
		{"id": "ok", "op": "browser.wait", "args": {"selector": "#q"}},
		{"id": "report", "op": "chat.send", "args": {"text": "会員サイトにログインできました"}}
	]}`, site)
	res, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: "会員サイトの確認", Scenario: json.RawMessage(login), Triggers: []Trigger{}})
	if err != nil {
		t.Fatal(err)
	}
	task := res.Task.ID
	run, _ := o.a.StartTask(task, RunTrigger{Type: TriggerManual}, "")
	o.wait(t, run.ID, store.RunFailed)
	waitFor(t, "失敗カードが出ない", func() bool { return o.lastCard(store.CardFailure) == run.ID })

	// 失敗の原因を聞く: タスク・実行の記録・ログ・秘密情報の一覧を見て、パスワードの入力を頼む。
	o.say(t, "会員サイトの確認が失敗したみたい。どうなってる?",
		load("1", "list_tasks", "get_task", "list_runs", "get_run_log", "list_secrets", "request_secret"),
		call("2", "list_tasks", map[string]any{}),
		call("3", "get_task", map[string]any{"id": task}),
		call("4", "list_runs", map[string]any{"task_id": task}),
		call("5", "get_run_log", map[string]any{"run_id": run.ID}),
		call("6", "list_secrets", map[string]any{}),
		call("7", "request_secret", map[string]any{"origin": site, "name": "password", "reason": "会員サイトへのログインに使います"}),
		fakeai.Reply{Text: "パスワードが登録されていなかったので失敗しました。入力をお願いします。"})
	for id, want := range map[string]string{"2": "会員サイトの確認", "3": "#pass", "4": run.ID, "5": "password", "6": "[]"} {
		if got := o.toolResult(t, id); !strings.Contains(got, want) {
			t.Errorf("ツールの結果 %s に %q がありません: %s", id, want, got)
		}
	}
	if err := o.a.SubmitSecret(o.cardRef(t, store.CardSecret), "s3cret"); err != nil {
		t.Fatal(err)
	}
	o.settle(t)

	// 続きから動かす。
	o.say(t, "入れました。止まったところから続けて", load("8", "resume_run"), call("9", "resume_run", map[string]any{"run_id": run.ID}),
		fakeai.Reply{Text: "続きから動かしました。"})
	o.wait(t, run.ID, store.RunSucceeded)
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool { return strings.Contains(s, "会員サイトにログインできました") }) {
		t.Fatalf("続きから動いていない: %q", o.chatTexts())
	}
	o.noSecretInRecords(t, run.ID, "s3cret")

	// 一度だけの調べもの: 操作を探して定義を読み、ページの HTML で価格の要素を調べてから、価格を読む。
	// どちらも単発のシナリオを承認してもらって動かす。
	structure := fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/price"}},
		{"id": "html", "op": "browser.html", "args": {"selector": "body"}, "as": "h"}
	], "output": "$h"}`, site)
	price := fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/price"}},
		{"id": "read", "op": "browser.text", "args": {"selector": "#price"}, "as": "p"}
	], "output": "$p"}`, site)
	o.say(t, "今の価格を一度だけ調べて",
		load("10", "search_operations", "read_operation", "run_scenario"),
		call("11", "search_operations", map[string]any{"query": "HTML"}),
		call("12", "read_operation", map[string]any{"name": "browser.html"}),
		call("13", "run_scenario", map[string]any{"scenario": json.RawMessage(structure), "purpose": "価格のページの構造を調べる"}),
		fakeai.Reply{Text: "ページの構造を調べるので、承認をお願いします。"})
	if got := o.toolResult(t, "11"); !strings.Contains(got, "browser.html") {
		t.Errorf("操作を探しても browser.html が出ない: %s", got)
	}
	if got := o.toolResult(t, "12"); !strings.Contains(got, "selector") {
		t.Errorf("browser.html の定義に selector がない: %s", got)
	}
	o.llm.Push(call("13b", "run_scenario", map[string]any{"scenario": json.RawMessage(price), "purpose": "今の価格を読む"}))
	o.llm.Push(fakeai.Reply{Text: "価格は #price にありました。読むので、承認をお願いします。"})
	if err := o.a.Decide(o.cardRef(t, store.CardApproval), DecisionOnce, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "構造を調べた結果が届かない", func() bool {
		return slices.ContainsFunc(o.chatTexts(), func(s string) bool { return strings.HasPrefix(s, "価格は #price にありました。") })
	})
	if !slices.ContainsFunc(o.llm.Requests(), func(r json.RawMessage) bool { return strings.Contains(string(r), `span id=\\\"price\\\"`) }) {
		t.Error("コーディネーターにページの HTML が届いていない")
	}
	o.llm.Push(fakeai.Reply{Text: "今の価格は 1000 円です。"})
	if err := o.a.Decide(o.cardRef(t, store.CardApproval), DecisionOnce, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "単発の結果が届かない", func() bool {
		return slices.ContainsFunc(o.chatTexts(), func(s string) bool { return s == "今の価格は 1000 円です。" })
	})

	// 長く待っている実行を止める。
	wait := `{"steps": [{"id": "nap", "op": "time.sleep", "args": {"seconds": 3600}}, {"id": "report", "op": "chat.send", "args": {"text": "1 時間たちました"}}]}`
	res2, err := o.a.SaveTask(AuthorHuman, "", TaskSpec{Title: "1 時間後の通知", Scenario: json.RawMessage(wait), Triggers: []Trigger{}})
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := o.a.StartTask(res2.Task.ID, RunTrigger{Type: TriggerManual}, "")
	o.wait(t, waiting.ID, store.RunWaiting)
	o.say(t, "待っている通知はもう要らないので止めて", load("14", "cancel_run"), call("15", "cancel_run", map[string]any{"run_id": waiting.ID}),
		fakeai.Reply{Text: "止めました。"})
	if r, _ := o.a.db.Run(waiting.ID); r.Status != store.RunCanceled {
		t.Fatalf("止まっていない: %s", r.Status)
	}

	// 無効にする・消すは、利用者の承認のあとで効く。
	o.say(t, "1 時間後の通知のタスクは無効にして", load("16", "set_task_enabled"),
		call("17", "set_task_enabled", map[string]any{"id": res2.Task.ID, "enabled": false}), fakeai.Reply{Text: "承認をお願いします。"})
	if err := o.a.Decide(o.cardRef(t, store.CardApproval), DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	o.say(t, "会員サイトの確認はもう要らないので消して", load("18", "delete_task"),
		call("19", "delete_task", map[string]any{"id": task}), fakeai.Reply{Text: "承認をお願いします。"})
	deleteCard := o.cardRef(t, store.CardApproval)
	if err := o.a.Decide(deleteCard, DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	// タスクが消えても、チャットに残る削除の承認カードは読める。
	if v, err := o.a.ApprovalView(deleteCard); err != nil || v.Status != store.ApprovalApproved || v.Task != nil {
		t.Fatalf("消したタスクの承認カード: %+v %v", v, err)
	}
	rows, _ := o.a.TaskRows()
	if len(rows) != 1 || rows[0].ID != res2.Task.ID || rows[0].Enabled {
		t.Fatalf("タスク: %+v", rows)
	}
}

// シナリオの中の LLM にツールを持たせて調べさせる: LLM は単発のシナリオで価格のページを読み、Jev に判断させて、
// 報告文を書く。許していないサイトを読もうとすると断られる。画面の画像を Jev に見せて判断させる。
func TestOperationLLMWithTools(t *testing.T) {
	o := openOperation(t)
	site := o.portal.URL
	other := newOffice(t).URL
	o.jev.Set("notify", map[string]any{"noul": 0.8})
	o.jev.Set("broken", map[string]any{"noul": 0.1})
	read := func(url string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/price"}},
			{"id": "read", "op": "browser.text", "args": {"selector": "#price"}, "as": "p"}
		], "output": "$p | tonumber"}`, url))
	}
	script := []fakeai.Reply{
		load("a1", "run_scenario", "jev"),
		call("a2", "run_scenario", map[string]any{"scenario": read(other)}),
		call("a3", "run_scenario", map[string]any{"scenario": read(site)}),
		call("a4", "jev", map[string]any{"state": map[string]any{"price": 1000}, "questions": map[string]any{
			"notify": map[string]any{"type": "noul", "instructions": "利用者に知らせるべき価格か"}}}),
		{Text: "価格は 1000 円で、知らせるべき水準です。"},
	}
	var mu sync.Mutex
	o.llm.Answer("agent", func(fakeai.Request) fakeai.Reply {
		mu.Lock()
		defer mu.Unlock()
		r := script[0]
		if len(script) > 1 {
			script = script[1:]
		}
		return r
	})
	sc := fmt.Sprintf(`{"steps": [
		{"id": "ask", "op": "llm.chat", "args": {"model": "fake/agent", "tools": ["%s", "jev"]},
			"with": {"prompt": "\"価格のページを読んで、知らせるべきか判断し、報告文を書いてください\""}, "as": "text"},
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/price"}},
		{"id": "shot", "op": "browser.screenshot", "as": "shot"},
		{"id": "look", "op": "jev.judge", "args": {"questions": {"broken": {"type": "noul", "instructions": "画面が崩れているか"}}},
			"with": {"state": "\"$image0 の画面\"", "images": "[$shot]"}, "as": "j"},
		{"id": "report", "op": "chat.send", "with": {"text": "$text + (if $j.broken.noul > 0.5 then \"(画面が崩れています)\" else \"\" end)"}}
	]}`, site)
	run, rep := o.run(t, "価格の調査", sc, store.RunSucceeded)
	if ds := testutil.Dests(rep); !slices.Equal(ds, []string{site, "jev", "llm:fake"}) {
		t.Fatalf("承認に出る送り先: %v", ds)
	}
	if got := o.toolResult(t, "a2"); !strings.Contains(got, "許されていません") {
		t.Fatalf("許していないサイトを読めた: %s", got)
	}
	if got := o.toolResult(t, "a3"); got != "1000" {
		t.Fatalf("単発のシナリオの結果: %s", got)
	}
	if got := o.toolResult(t, "a4"); !strings.Contains(got, "0.8") {
		t.Fatalf("Jev の結果: %s", got)
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
		return strings.HasSuffix(s, "価格は 1000 円で、知らせるべき水準です。")
	}) {
		t.Fatalf("チャットへの報告: %q\n%s", o.chatTexts(), o.log(run.ID))
	}
	reqs := o.jev.Requests()
	if len(reqs) != 2 || !strings.Contains(string(reqs[1]), "image") {
		t.Fatalf("Jev への要求: %d 件 %.300s", len(reqs), reqs[len(reqs)-1])
	}
}

// 月末の勤怠の提出: メニューから勤怠を開き、月を表示名で選び、読み込みが終わるのを待って表から合計時間を出し、
// 備考を全選択して書き直し、確認のチェックを入れて、確認のダイアログに OK して提出する。
func timesheetScenario(site, dialog string) string {
	return fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/portal"}},
		{"id": "menu", "op": "browser.hover", "args": {"selector": "#menu"}},
		{"id": "go", "op": "browser.click", "args": {"selector": "text=勤怠"}},
		{"id": "month", "op": "browser.select", "args": {"selector": "#month", "label": "2026年12月"}},
		{"id": "loaded", "op": "browser.wait", "args": {"selector": "#loading", "state": "hidden"}},
		{"id": "days", "op": "browser.table", "args": {"selector": "#days"}, "as": "days"},
		{"id": "sum", "set": {"total": "$days | map(.[\"時間\"] | tonumber) | add"}},
		{"id": "selall", "op": "browser.press", "args": {"selector": "#remark", "key": "ControlOrMeta+A"}},
		{"id": "remark", "op": "browser.type", "with": {"selector": "\"#remark\"", "text": "\"合計 \\($total) 時間\""}},
		{"id": "ok", "op": "browser.check", "args": {"selector": "text=内容を確認しました"}},
		{"id": "errors", "op": "browser.texts", "args": {"selector": ".error"}, "as": "errors"},
		{"id": "invalid", "if": "$errors | length > 0", "then": [{"id": "stop", "fail": "\"入力にエラーがあります: \" + ($errors | join(\"、\"))"}]},
		{"id": "locked", "op": "browser.attr", "args": {"selector": "#submit", "name": "disabled"}, "as": "locked"},
		{"id": "cannot", "if": "$locked | any(. != null)", "then": [{"id": "stop2", "fail": "\"提出ボタンが押せません\""}]},
		{"id": "submit", "op": "browser.click", "args": {"selector": "#submit"%[2]s}, "as": "asked"},
		{"id": "done", "op": "browser.wait", "args": {"selector": "#status", "timeout": 3}},
		{"id": "re", "op": "browser.reload"},
		{"id": "status", "op": "browser.text", "args": {"selector": "#status"}, "as": "status"},
		{"id": "back", "op": "browser.back"},
		{"id": "fwd", "op": "browser.forward", "as": "page"},
		{"id": "report", "op": "chat.send", "with": {"text": "\"12月の勤怠(合計 \\($total) 時間)を\\($status)にしました\""}}
	], "output": "{asked: $asked, status: $status, page: $page.url}"}`, site, dialog)
}

func TestOperationTimesheet(t *testing.T) {
	o := openOperation(t)
	site := newOffice(t)
	run, _ := o.run(t, "勤怠の提出", timesheetScenario(site.URL, `, "dialog": "accept"`), store.RunSucceeded)
	var out struct{ Asked, Status, Page string }
	json.Unmarshal(run.Output, &out)
	if out.Asked != "12月分を提出しますか?" || out.Status != "提出済み" || out.Page != site.URL+"/timesheet/done" {
		t.Fatalf("出力: %s\n%s", run.Output, o.log(run.ID))
	}
	if !slices.Equal(site.timesheets, []string{"12: 合計 24 時間"}) {
		t.Fatalf("サイトが受け取った勤怠: %q", site.timesheets)
	}
	if !slices.ContainsFunc(o.chatTexts(), func(s string) bool {
		return strings.Contains(s, "12月の勤怠(合計 24 時間)を提出済みにしました")
	}) {
		t.Fatalf("チャットへの報告がない: %q", o.chatTexts())
	}

	// 確認のダイアログへの答えを書き忘れると、ダイアログはキャンセルされて提出されず、提出済みの表示を待って失敗する。
	run, _ = o.run(t, "勤怠の提出(ダイアログの答えなし)", timesheetScenario(site.URL, ""), store.RunFailed)
	if run.ErrorStep != "done" || !strings.Contains(run.Error, "表示されませんでした") || len(site.timesheets) != 1 {
		t.Fatalf("失敗: %s %s %q", run.ErrorStep, run.Error, site.timesheets)
	}
	if !strings.Contains(o.log(run.ID), "ダイアログ「12月分を提出しますか?」にキャンセルしました") {
		t.Fatalf("ダイアログの記録がない:\n%s", o.log(run.ID))
	}
}

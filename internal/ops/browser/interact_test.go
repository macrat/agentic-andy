package browser_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/testutil"
)

// uiPage は、キー・マウス・フォームの部品・表・ダイアログを試すページ。起きたことを #log に書く。
const uiPage = `<!doctype html><html><head><title>ui</title><style>
#menu ul { display: none } #menu:hover ul { display: block }
</style></head><body>
<script>const log = s => { document.getElementById("log").textContent += s + ";" }</script>
<p id="log"></p>
<input id="name" value="古い名前">
<input id="next" onfocus="log('next')">
<textarea id="memo" oninput="log('memo=' + this.value)"></textarea>
<div id="keys" tabindex="0" onkeydown="['Control', 'Shift'].includes(event.key) || log((event.ctrlKey ? 'C+' : '') + (event.shiftKey ? 'S+' : '') + event.key)">キー</div>
<button id="dbl" ondblclick="log('dbl')">ダブル</button>
<button id="ctx" oncontextmenu="log('ctx'); return false">右</button>
<button id="mod" onclick="log(event.shiftKey ? 'shift-click' : 'click')">修飾</button>
<div id="menu">メニュー<ul><li><a id="item" href="#" onclick="log('item')">項目</a></li></ul></div>
<label><input type="checkbox" id="agree" onchange="log('agree=' + this.checked)">同意する</label>
<nav style="display: none"><a href="#" onclick="log('hidden')">ログイン</a></nav><a href="#" onclick="log('login')">ログイン</a>
<label><input type="checkbox" style="display: none" onchange="log('news=' + this.checked)"><span>お知らせを受け取る</span></label>
<a href="/file">CSV</a>
<span style="display: none">送る</span><button style="text-transform: uppercase" onclick="log('send')">送る (send)</button>
<select id="pref" style="display: none" onchange="log('pref=' + this.value)"><option value="13">東京都</option><option value="27">大阪府</option></select>
<table id="t"><tr></tr><tr><th>名前</th><th>金額</th></tr><tr><td>交通費</td><td>1,200</td></tr><tr><td>書籍代</td><td>3,000</td></tr></table>
<p id="spinner">読み込み中</p>
<p id="busy">処理中</p><p>処理中の一覧</p><script>setTimeout(() => document.getElementById("busy").style.display = "none", 400)</script>
<a href="#" onclick="log('in')">入る<span style="display: none">入る</span></a><script>setTimeout(() => document.getElementById("spinner").remove(), 400)</script>
<button onclick="log(confirm('削除しますか?') ? 'yes' : 'no')">削除</button>
<button id="ask" onclick="log('name=' + prompt('名前は?'))">質問</button>
<input type="submit" value="送信" onclick="log('submit')">
</body></html>`

func uiSite(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/file" {
			w.Header().Set("Content-Disposition", "attachment; filename=a.csv")
			fmt.Fprint(w, "a,b")
			return
		}
		if r.URL.Path == "/second" {
			fmt.Fprint(w, `<!doctype html><title>second</title><p id="n">2</p>`)
			return
		}
		fmt.Fprint(w, uiPage)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestInteractions(t *testing.T) {
	needBrowser(t)
	srv := uiSite(t)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/"}},
		{"id": "selall", "op": "browser.press", "args": {"selector": "#name", "key": "ControlOrMeta+A"}},
		{"id": "rename", "op": "browser.type", "args": {"selector": "#name", "text": "新しい名前"}},
		{"id": "memo", "op": "browser.type", "args": {"selector": "#memo", "text": "a", "clear": true}},
		{"id": "memo2", "op": "browser.type", "args": {"selector": "#memo", "text": "b", "clear": true}},
		{"id": "tab", "op": "browser.press", "args": {"selector": "#name", "key": "Tab"}},
		{"id": "k1", "op": "browser.press", "args": {"selector": "#keys", "key": "Control+Shift+K"}},
		{"id": "k2", "op": "browser.press", "args": {"selector": "#keys", "key": "F5"}},
		{"id": "dbl", "op": "browser.click", "args": {"selector": "#dbl", "count": 2}},
		{"id": "ctx", "op": "browser.click", "args": {"selector": "#ctx", "button": "right"}},
		{"id": "mod", "op": "browser.click", "args": {"selector": "#mod", "modifiers": ["Shift"]}},
		{"id": "hover", "op": "browser.hover", "args": {"selector": "#menu"}},
		{"id": "item", "op": "browser.click", "args": {"selector": "text=項目"}},
		{"id": "agree", "op": "browser.check", "args": {"selector": "#agree"}},
		{"id": "again", "op": "browser.check", "args": {"selector": "#agree"}},
		{"id": "login", "op": "browser.click", "args": {"selector": "text=ログイン"}},
		{"id": "news", "op": "browser.check", "args": {"selector": "text=お知らせを受け取る"}},
		{"id": "csv", "op": "browser.click", "args": {"selector": "text=CSV"}},
		{"id": "send", "op": "browser.click", "args": {"selector": "text=送る"}},
		{"id": "upper", "op": "browser.click", "args": {"selector": "text=送る (SEND)"}},
		{"id": "lower", "op": "browser.click", "args": {"selector": "text=送る (send)"}},
		{"id": "pref", "op": "browser.select", "args": {"selector": "#pref", "label": "大阪府"}},
		{"id": "table", "op": "browser.table", "args": {"selector": "#t"}, "as": "rows"},
		{"id": "cell", "op": "browser.texts", "args": {"selector": "xpath=//table//tr[4]/td"}, "as": "third"},
		{"id": "loaded", "op": "browser.wait", "args": {"selector": "#spinner", "state": "hidden"}},
		{"id": "loaded2", "op": "browser.wait", "args": {"selector": "text=処理中", "state": "hidden"}},
		{"id": "in", "op": "browser.click", "args": {"selector": "text=入る"}},
		{"id": "no", "op": "browser.click", "args": {"selector": "text=削除"}, "as": "d1"},
		{"id": "yes", "op": "browser.click", "args": {"selector": "text=削除", "dialog": "accept"}},
		{"id": "ask", "op": "browser.click", "args": {"selector": "#ask", "dialog": "accept", "dialog_text": "アリス"}},
		{"id": "submit", "op": "browser.click", "args": {"selector": "text=送信"}},
		{"id": "log", "op": "browser.text", "args": {"selector": "#log"}, "as": "log"},
		{"id": "name", "op": "browser.text", "args": {"selector": "#name"}},
		{"id": "go", "op": "browser.open", "args": {"url": "%[1]s/second"}},
		{"id": "back", "op": "browser.back"},
		{"id": "fwd", "op": "browser.forward", "as": "f"},
		{"id": "re", "op": "browser.reload", "as": "r"}
	], "output": "{rows: $rows, third: $third, d1: $d1, log: $log, f: $f.title, r: $r.title}"}`, srv.URL))
	if r := scenario.Check(s, catalog(), scenario.CheckOptions{}); !r.OK() {
		t.Fatal(r.Err())
	}
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	got := out.Output.(map[string]any)
	wantLog := "memo=a;memo=;memo=b;next;C+S+K;F5;dbl;ctx;shift-click;item;agree=true;login;news=true;send;send;send;pref=27;in;no;yes;name=アリス;submit;"
	if got["log"] != wantLog {
		t.Errorf("起きたこと:\n got %v\nwant %v", got["log"], wantLog)
	}
	if !reflect.DeepEqual(got["rows"], []any{map[string]any{"名前": "交通費", "金額": "1,200"}, map[string]any{"名前": "書籍代", "金額": "3,000"}}) {
		t.Errorf("表: %v", got["rows"])
	}
	if !reflect.DeepEqual(got["third"], []any{"書籍代", "3,000"}) {
		t.Errorf("XPath: %v", got["third"])
	}
	if got["d1"] != "削除しますか?" || got["f"] != "second" || got["r"] != "second" {
		t.Errorf("ダイアログ・履歴: %v", got)
	}
	logs := fmt.Sprint(j.Events)
	if !strings.Contains(logs, "ダイアログ「削除しますか?」にキャンセルしました") || !strings.Contains(logs, "ダイアログ「削除しますか?」にOK しました") {
		t.Errorf("ダイアログの記録: %s", logs)
	}
	var value string
	for _, e := range j.Events {
		if e.Step == "name" {
			value = fmt.Sprint(e.Data)
		}
	}
	if value != "新しい名前" {
		t.Errorf("全選択して入れ直した値: %s", value)
	}
}

func TestInteractionArgsAreChecked(t *testing.T) {
	for _, c := range []struct{ step, err string }{
		{`{"id": "k", "op": "browser.press", "args": {"key": "Ctrl+A"}}`, "Ctrl"},
		{`{"id": "k", "op": "browser.press", "args": {"key": "Control+Enterr"}}`, "Enterr"},
		{`{"id": "c", "op": "browser.click", "args": {"selector": "a", "button": "back"}}`, "button"},
		{`{"id": "c", "op": "browser.click", "args": {"selector": "a", "count": 3}}`, "count"},
		{`{"id": "c", "op": "browser.click", "args": {"selector": "a", "modifiers": ["Hyper"]}}`, "Hyper"},
		{`{"id": "c", "op": "browser.click", "args": {"selector": "a", "dialog": "ok"}}`, "dialog"},
		{`{"id": "s", "op": "browser.select", "args": {"selector": "a"}}`, "label"},
		{`{"id": "w", "op": "browser.wait", "args": {"selector": "a", "state": "gone"}}`, "state"},
	} {
		s := testutil.Parse(t, `{"steps": [{"id": "open", "op": "browser.open", "args": {"url": "https://example.com/"}}, `+c.step+`]}`)
		if r := scenario.Check(s, catalog(), scenario.CheckOptions{}); r.OK() || !strings.Contains(r.Err().Error(), c.err) {
			t.Errorf("%s: %v", c.step, r.Err())
		}
	}
}

// 新しいタブで開くリンク・window.open は同じタブで開く。許可していないサイトへは、新しいタブを使っても行けない
// (フォームに入れたデータが届かない)。
func TestNewTabsStayInOrigins(t *testing.T) {
	needBrowser(t)
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			fmt.Fprintf(w, `<a id="same" href="/next" target="_blank">次へ</a>
				<button id="js" onclick="window.open('/popup')">開く</button>
				<form action="%[1]s/x" target="_blank"><input id="q" name="q"><button id="go">送る</button></form>
				<a id="out" href="%[1]s/y">外</a>`, other.URL)
		case "/base":
			fmt.Fprint(w, `<base target="_blank"><a id="based" href="/based">次へ</a>
				<button id="checked" onclick="if (!window.open('/opened')) document.body.innerHTML = '<h1>止められた</h1>'">開く</button>`)
		case "/frames":
			fmt.Fprint(w, `<p id="top">外</p><iframe name="f" src="/empty"></iframe>
				<button id="toframe" onclick="window.open('/framed', 'f')">開く</button>`)
		case "/empty":
		default:
			fmt.Fprintf(w, `<h1>%s</h1>`, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%[1]s/"}},
		{"id": "same", "op": "browser.click", "args": {"selector": "#same"}},
		{"id": "h1", "op": "browser.text", "args": {"selector": "h1"}, "as": "a"},
		{"id": "back", "op": "browser.back"},
		{"id": "js", "op": "browser.click", "args": {"selector": "#js"}},
		{"id": "h2", "op": "browser.text", "args": {"selector": "h1"}, "as": "b"},
		{"id": "base", "op": "browser.open", "args": {"url": "%[1]s/base"}},
		{"id": "based", "op": "browser.click", "args": {"selector": "#based"}},
		{"id": "h3", "op": "browser.text", "args": {"selector": "h1"}, "as": "c"},
		{"id": "back2", "op": "browser.back"},
		{"id": "checked", "op": "browser.click", "args": {"selector": "#checked"}},
		{"id": "h4", "op": "browser.wait", "args": {"selector": "text=/opened"}},
		{"id": "frames", "op": "browser.open", "args": {"url": "%[1]s/frames"}},
		{"id": "toframe", "op": "browser.click", "args": {"selector": "#toframe"}},
		{"id": "h5", "op": "browser.text", "args": {"selector": "h1"}, "as": "d"},
		{"id": "top", "op": "browser.text", "args": {"selector": "#top"}, "as": "e"}
	], "output": "[$a, $b, $c, $d, $e]"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, []any{"/next", "/popup", "/based", "/framed", "外"}) {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	for _, step := range []string{
		`{"id": "go", "op": "browser.click", "args": {"selector": "#go"}}`,
		`{"id": "go", "op": "browser.click", "args": {"selector": "#out", "modifiers": ["Shift"]}}`,
		`{"id": "go", "op": "browser.click", "args": {"selector": "#out", "button": "middle"}}`,
		`{"id": "go", "op": "browser.click", "args": {"selector": "#go", "modifiers": ["Shift"]}}`,
		`{"id": "go", "op": "browser.click", "args": {"selector": "#go", "modifiers": ["Control"]}}`,
		`{"id": "go", "op": "browser.press", "args": {"selector": "#q", "key": "Shift+Enter"}}`,
	} {
		s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
			{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
			{"id": "q", "op": "browser.type", "args": {"selector": "#q", "text": "秘密のデータ"}},
			%s,
			{"id": "pause", "op": "time.sleep", "args": {"seconds": 0.5}}
		]}`, srv.URL, step))
		testutil.Run(t, s, catalog(), testutil.NewServices())
		if n := hits.Load(); n != 0 {
			t.Fatalf("%s: 許可していないサイトに %d 回届きました", step, n)
		}
	}
}

// iframe の中の要素も、ページの要素と同じように指して操作できる。
func TestIframe(t *testing.T) {
	needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/inner" {
			fmt.Fprint(w, `<p id="log"></p><input id="q"><select id="s" onchange="document.getElementById('log').textContent += 's=' + this.value + ';'"><option value="1">一</option><option value="2">二</option></select>
				<button onclick="document.getElementById('log').textContent += 'q=' + document.getElementById('q').value + ';'">検索</button>
				<table id="t"><tr></tr><tr><th>名前</th></tr><tr><td>中</td></tr></table>`)
			return
		}
		fmt.Fprint(w, `<h1>外</h1><iframe src="/inner" style="width: 600px; height: 300px"></iframe>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "ready", "op": "browser.wait", "args": {"selector": "#q"}},
		{"id": "q", "op": "browser.type", "args": {"selector": "#q", "text": "請求書"}},
		{"id": "s", "op": "browser.select", "args": {"selector": "#s", "label": "二"}},
		{"id": "go", "op": "browser.click", "args": {"selector": "text=検索"}},
		{"id": "t", "op": "browser.table", "args": {"selector": "#t"}, "as": "rows"},
		{"id": "log", "op": "browser.text", "args": {"selector": "#log"}, "as": "log"}
	], "output": "{rows: $rows, log: $log}"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	want := map[string]any{"rows": []any{map[string]any{"名前": "中"}}, "log": "s=2;q=請求書;"}
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, want) {
		t.Fatalf("%+v %+v", out, j.Events)
	}
}

// 選択肢がなくて選べなかったときは、送ったことにしない(直して再開すると、もう一度選ぶ)。
func TestSelectMissingOptionIsNotSent(t *testing.T) {
	needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<select id="s"><option value="1">一</option></select>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "s", "op": "browser.select", "args": {"selector": "#s", "label": "三"}}
	]}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || !strings.Contains(out.Error, "の選択肢がありません") {
		t.Fatalf("%+v", out)
	}
	for _, e := range j.Events {
		if e.Kind == engine.EventSent || e.Kind == engine.EventUncertain {
			t.Fatalf("選べなかったのに送ったことにした: %+v", j.Events)
		}
	}
}

// 選んでいるラジオボタンは押しても外れないので、外せないことをエラーにする。
// ページを移動している間も、移動先の要素が出るまで待てる。
func TestRadioAndWaitAcrossNavigation(t *testing.T) {
	needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/done" {
			fmt.Fprint(w, `<p id="result">完了</p>`)
			return
		}
		fmt.Fprint(w, `<label><input type="radio" name="p" id="a" checked>A</label><label><input type="radio" name="p" id="b">B</label>
			<button id="go" onclick="setTimeout(() => location.href = '/done', 500)">進む</button>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "go", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "wait", "op": "browser.wait", "args": {"selector": "#result"}},
		{"id": "back", "op": "browser.back"},
		{"id": "off", "op": "browser.check", "args": {"selector": "#a", "checked": false}}
	]}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "off" || !strings.Contains(out.Error, "外れませんでした") {
		t.Fatalf("%+v %+v", out, j.Events)
	}
}

// 右クリックと中ボタンのクリックで、フォームを送らない(ブラウザと同じ)。
// 「このページを離れますか」を出すページでも、リンクのクリックで移動する。
func TestAuxClickAndBeforeUnload(t *testing.T) {
	needBrowser(t)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch {
		case r.Method == http.MethodPost:
			posts.Add(1)
			fmt.Fprint(w, `<h1>送信</h1>`)
		case r.URL.Path == "/next":
			fmt.Fprint(w, `<h1>次</h1>`)
		default:
			fmt.Fprint(w, `<form method="post"><button id="send">送る</button></form>
				<input id="memo" oninput="window.onbeforeunload = e => { e.preventDefault(); return '' }">
				<a id="next" href="/next">次へ</a>`)
		}
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "right", "op": "browser.click", "args": {"selector": "#send", "button": "right"}},
		{"id": "middle", "op": "browser.click", "args": {"selector": "#send", "button": "middle"}},
		{"id": "memo", "op": "browser.type", "args": {"selector": "#memo", "text": "書きかけ"}},
		{"id": "next", "op": "browser.click", "args": {"selector": "#next"}},
		{"id": "h1", "op": "browser.text", "args": {"selector": "h1"}, "as": "h"}
	], "output": "$h"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded || out.Output != "次" {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	if n := posts.Load(); n != 0 {
		t.Fatalf("右クリックか中ボタンのクリックでフォームを %d 回送りました", n)
	}
}

// 改行を含む文字は textarea には入れられ、1 行の入力欄では(Enter でフォームを送らないよう)断る。
func TestTypeNewline(t *testing.T) {
	needBrowser(t)
	srv := uiSite(t)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "memo", "op": "browser.type", "args": {"selector": "#memo", "text": "1 行目\n2 行目"}},
		{"id": "name", "op": "browser.type", "args": {"selector": "#name", "text": "a\nb"}}
	]}`, srv.URL))
	out, _ := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "name" || !strings.Contains(out.Error, "1 行の入力欄") {
		t.Fatalf("%+v", out)
	}
}

// 入力の場所にできない要素でキーを押そうとしたら、何を指せばよいかを伝えて断る。
func TestPressUnfocusable(t *testing.T) {
	needBrowser(t)
	srv := uiSite(t)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "esc", "op": "browser.press", "args": {"selector": "#log", "key": "Escape"}}
	]}`, srv.URL))
	out, _ := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "esc" || !strings.Contains(out.Error, "入力の場所にできない要素") {
		t.Fatalf("%+v", out)
	}
}

// ページの中の、許可していないオリジンの iframe やページ自身のポップアップは、操作を妨げない。
func TestPageSideEffects(t *testing.T) {
	needBrowser(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "広告") }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/paid" {
			fmt.Fprint(w, `<h1 id="paid">支払いました</h1>`)
			return
		}
		fmt.Fprintf(w, `<!doctype html><script>const log = s => { document.getElementById("log").textContent += s + ";" }</script>
			<p id="log"></p>
			<button id="print" onclick="const w = window.open(); w.document.write('印刷'); log('print')">印刷</button>
			<button id="pay" onclick="const w = window.open(''); setTimeout(() => { w.location.href = '/paid' }, 50)">支払う</button>
			<textarea id="memo"></textarea>
			<nav style="display: none"><a href="#">ログイン</a></nav><button>ログイン する</button>
			<table><tr><td>税込</td><td>1,100</td></tr></table>
			<iframe src="%s/ad"></iframe>`, other.URL)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "print", "op": "browser.click", "args": {"selector": "#print"}},
		{"id": "memo", "op": "browser.type", "args": {"selector": "#memo", "text": "一行目\r\n二行目"}},
		{"id": "wait", "op": "browser.wait", "args": {"selector": "text=ログイン", "timeout": 3}},
		{"id": "log", "op": "browser.text", "args": {"selector": "#log"}, "as": "log"},
		{"id": "memo2", "op": "browser.text", "args": {"selector": "#memo"}, "as": "memo"},
		{"id": "cell", "op": "browser.text", "args": {"selector": "xpath=//td[2]/text()"}, "as": "cell"},
		{"id": "pay", "op": "browser.click", "args": {"selector": "#pay"}},
		{"id": "paid", "op": "browser.text", "args": {"selector": "#paid"}, "as": "paid"}
	], "output": "[$log, $memo, $cell, $paid]"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, []any{"print;", "一行目\n二行目", "1,100", "支払いました"}) {
		t.Fatalf("%+v %+v", out, j.Events)
	}
}

// フォームを送った結果のページを読み込み直すと送信をやり直すので、止めてエラーにする。
func TestReloadDoesNotResendForms(t *testing.T) {
	needBrowser(t)
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Method == http.MethodPost {
			posts.Add(1)
			fmt.Fprint(w, `<h1>注文しました</h1>`)
			return
		}
		fmt.Fprint(w, `<form method="post" action="/order#done"><button id="go">注文する</button></form>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "go", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "re", "op": "browser.reload"}
	]}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || out.Step != "re" || !strings.Contains(out.Error, "フォームの送信をやり直す") {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	if n := posts.Load(); n != 1 {
		t.Fatalf("注文を %d 回送りました", n)
	}
}

// iframe の名前を指すリンクとフォームは、ページごとではなく、その iframe で開く。
func TestLinksIntoNamedIframe(t *testing.T) {
	needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<a id="link" href="/framed" target="f">中へ</a> <a id="top" href="/moved" target="top">移る</a>
				<form action="/sent" target="f"><input name="q" value="1"><button id="go">送る</button></form>
				<iframe name="f" src="/empty"></iframe>`)
		default:
			fmt.Fprintf(w, `<h1>%s</h1>`, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "link", "op": "browser.click", "args": {"selector": "#link"}},
		{"id": "w1", "op": "browser.wait", "args": {"selector": "text=/framed"}},
		{"id": "go", "op": "browser.click", "args": {"selector": "#go"}},
		{"id": "w2", "op": "browser.wait", "args": {"selector": "text=/sent"}},
		{"id": "url", "op": "browser.url", "as": "u"},
		{"id": "top", "op": "browser.click", "args": {"selector": "#top"}},
		{"id": "url2", "op": "browser.url", "as": "u2"}
	], "output": "[$u.url, $u2.url]"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	// フレームの名前でない target(window のプロパティと同じ名前の top など)は、新しいタブでなく同じタブで開く。
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, []any{srv.URL + "/", srv.URL + "/moved"}) {
		t.Fatalf("%+v %+v", out, j.Events)
	}
}

// clear は contenteditable の入力欄も消す。知らせるだけのダイアログ(alert)は、キャンセルしたとは記録しない。
func TestClearEditableAndAlertLog(t *testing.T) {
	needBrowser(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<div id="ed" contenteditable="true">前の文</div><button onclick="alert('保存しました')">保存</button>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "type", "op": "browser.type", "args": {"selector": "#ed", "text": "新しい文", "clear": true}},
		{"id": "read", "op": "browser.text", "args": {"selector": "#ed"}, "as": "v"},
		{"id": "save", "op": "browser.click", "args": {"selector": "text=保存"}}
	], "output": "$v"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Succeeded || out.Output != "新しい文" {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	logs := fmt.Sprint(j.Events)
	if !strings.Contains(logs, "ダイアログ「保存しました」にOK しました") || strings.Contains(logs, "キャンセル") {
		t.Fatalf("%s", logs)
	}
}

// 同じページの中の履歴(#...)を戻れる。text= で指したリンクの行き先と属性を読める。同じ見出しの列を分ける。
// 文字の入力欄はチェックボックスとして扱わない。開いたページの JavaScript が足した iframe の移動は、働きかけの
// エラーにしない。
func TestSameDocumentHistoryAndTextTargets(t *testing.T) {
	needBrowser(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "広告") }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/article" {
			fmt.Fprintf(w, `<p id="a">記事</p><script>const f = document.createElement("iframe"); document.body.append(f); f.src = %q;</script>`, other.URL+"/ad")
			return
		}
		fmt.Fprint(w, `<a href="#details" id="hash">詳細へ</a><a href="/report" data-kind="r"><span>報告書</span></a>
			<a href="/article">記事へ</a><input id="email">
			<table id="t"><tr><th>金額</th><th>税</th><th>金額</th><th></th></tr><tr><td>100</td><td>10</td><td>110</td><td>x</td><td>y</td></tr></table>
			<p id="details" style="margin-top: 2000px">下</p>`)
	}))
	t.Cleanup(srv.Close)
	s := testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "hash", "op": "browser.click", "args": {"selector": "#hash"}},
		{"id": "back", "op": "browser.back", "as": "back"},
		{"id": "links", "op": "browser.links", "args": {"selector": "text=報告書"}, "as": "links"},
		{"id": "attr", "op": "browser.attr", "args": {"selector": "text=報告書", "name": "data-kind"}, "as": "attr"},
		{"id": "table", "op": "browser.table", "args": {"selector": "#t"}, "as": "rows"},
		{"id": "article", "op": "browser.click", "args": {"selector": "text=記事へ"}},
		{"id": "a", "op": "browser.text", "args": {"selector": "#a"}, "as": "a"}
	], "output": "{back: ($back.url | endswith(\"/\")), links: ($links | map(endswith(\"/report\"))), $attr, $rows, $a}"}`, srv.URL))
	out, j := testutil.Run(t, s, catalog(), testutil.NewServices())
	want := map[string]any{"back": true, "links": []any{true}, "attr": []any{"r"},
		"rows": []any{map[string]any{"金額": "100", "税": "10", "金額_": "110", "4": "x", "5": "y"}}, "a": "記事"}
	if out.Status != engine.Succeeded || !reflect.DeepEqual(out.Output, want) {
		t.Fatalf("%+v %+v", out, j.Events)
	}
	s = testutil.Parse(t, fmt.Sprintf(`{"steps": [
		{"id": "open", "op": "browser.open", "args": {"url": "%s/"}},
		{"id": "check", "op": "browser.check", "args": {"selector": "#email"}}
	]}`, srv.URL))
	out, j = testutil.Run(t, s, catalog(), testutil.NewServices())
	if out.Status != engine.Failed || !strings.Contains(out.Error, "チェックボックスかラジオボタンではありません") {
		t.Fatalf("%+v %+v", out, j.Events)
	}
}

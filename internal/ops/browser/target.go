package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/engine"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

var selectorArg = ArgSpec{Name: "selector", Type: TString, Required: true,
	Doc: `要素の指し方。CSS セレクタか、"text=ログイン" のように表示されている文字(ボタンの文字を含む)か、"xpath=//table/tr[2]" のような XPath`}

// target は要素の指し方。
type target struct {
	kind string // css、text、xpath
	q    string
	raw  string
}

func parseTarget(s string) (target, error) {
	if strings.TrimSpace(s) == "" {
		return target{}, errors.New("selector が空です")
	}
	for _, kind := range []string{"text", "xpath"} {
		if q, ok := strings.CutPrefix(s, kind+"="); ok {
			if strings.TrimSpace(q) == "" {
				return target{}, fmt.Errorf("selector %q の %s= のあとが空です", s, kind)
			}
			return target{kind, q, s}, nil
		}
	}
	return target{"css", s, s}, nil
}

func selector(args map[string]any) (target, error) {
	s, err := engine.ArgString(args, "selector")
	if err != nil {
		return target{}, err
	}
	return parseTarget(s)
}

// findJS は、要素の指し方に当てはまる要素を、文書の順に配列で返す関数。ページの中の iframe の中も探す。
// text= は、表示されている文字が同じ要素か文字を含む要素のうち、いちばん内側のもの。ページ全体で、
// 見えていて文字が同じもの、見えていて文字を含むもの、隠れていて文字が同じもの、隠れていて文字を含むものの順に、
// 最初にあった組だけを返す。ボタンの input は value を文字とみなす。
const findJS = `((kind, q) => {
	// ページと、その中の iframe(同じオリジンのもの)の文書。
	const docs = [];
	const walk = d => { docs.push(d); for (const f of d.querySelectorAll("iframe, frame")) { try { if (f.contentDocument) walk(f.contentDocument) } catch {} } };
	walk(document);
	if (kind === "css") return docs.flatMap(d => Array.from(d.querySelectorAll(q)));
	if (kind === "xpath") return docs.flatMap(d => {
		const r = d.evaluate(q, d, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
		return Array.from({length: r.snapshotLength}, (_, i) => r.snapshotItem(i));
	});
	const norm = s => (s || "").replace(/\s+/g, " ").trim();
	const want = norm(q);
	const label = e => e.tagName === "INPUT" && ["button", "submit", "reset"].includes(e.type) ? e.value : e.innerText;
	// innerText は重いので、空白を除いた textContent に含まれる要素だけを調べる(大文字と小文字は、
	// text-transform で変わるので区別しない)。
	const bare = want.replace(/ /g, "").toLowerCase();
	const all = docs.flatMap(d => Array.from(d.body ? d.body.querySelectorAll("*") : []))
		.filter(e => e.tagName === "INPUT" || (e.textContent || "").replace(/\s+/g, "").toLowerCase().includes(bare));
	const hit = f => {
		const xs = all.filter(e => f(norm(label(e))));
		return xs.filter(e => !xs.some(x => x !== e && e.contains(x)));
	};
	const shown = e => !e.checkVisibility || e.checkVisibility();
	const exact = hit(s => s === want), part = hit(s => s.includes(want));
	for (const xs of [exact.filter(shown), part.filter(shown), exact, part]) if (xs.length) return xs;
	return [];
})`

func (t target) call() string {
	k, _ := json.Marshal(t.kind)
	q, _ := json.Marshal(t.q)
	return fmt.Sprintf("%s(%s, %s)", findJS, k, q)
}

// one は、当てはまる最初の要素を指す chromedp のセレクタ。
func (t target) one() chromedp.JSPath { return chromedp.JSPath(t.call() + "[0] ?? null") }

// eachJS は、当てはまるすべての要素について式 expr(要素は e)の値を集める JavaScript。
func (t target) eachJS(expr string) string {
	return fmt.Sprintf("%s.map(e => %s)", t.call(), expr)
}

func (t target) String() string { return t.raw }

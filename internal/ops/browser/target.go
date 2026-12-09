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
// text= は、表示されている文字が同じ要素か文字を含む要素のうち、いちばん内側のもの。文字が同じものがあれば
// それだけを返す。prefer なら(働きかける要素を選ぶとき)、ページ全体で、見えていて文字が同じもの、見えていて
// 含むもの、隠れていて同じもの、隠れていて含むものの順に、最初にあった組だけを返す。ボタンの input は value を文字とみなす。
const findJS = `((kind, q, prefer) => {
	// ページと、その中の iframe(同じオリジンのもの)の文書。
	const docs = [];
	const walk = d => { docs.push(d); for (const f of d.querySelectorAll("iframe, frame")) { try { if (f.contentDocument) walk(f.contentDocument) } catch {} } };
	walk(document);
	if (kind === "css") return docs.flatMap(d => Array.from(d.querySelectorAll(q)));
	// xpath= で文字や属性のノードを指したときは、それを持つ要素にする。
	if (kind === "xpath") return [...new Set(docs.flatMap(d => {
		const r = d.evaluate(q, d, null, XPathResult.ORDERED_NODE_SNAPSHOT_TYPE, null);
		return Array.from({length: r.snapshotLength}, (_, i) => r.snapshotItem(i));
	}).map(n => n.nodeType === 1 ? n : n.nodeType === 2 ? n.ownerElement : n.parentElement).filter(Boolean))];
	const norm = s => (s || "").replace(/\s+/g, " ").trim();
	const want = norm(q);
	// innerText は重いので、空白を除いた textContent に含まれる要素だけを、一度ずつ調べる。
	// 大文字と小文字は text-transform で変わるので区別しない。
	const bare = want.replace(/ /g, "");
	const near = t => { t = (t || "").replace(/\s+/g, ""); return t.toLowerCase().includes(bare.toLowerCase()) || t.toUpperCase().includes(bare.toUpperCase()) };
	const all = docs.flatMap(d => Array.from(d.body ? d.body.querySelectorAll("*") : []))
		.filter(e => e.localName === "input" || near(e.textContent));
	const fold = s => s.toLowerCase();
	const text = new Map(all.map(e => [e, fold(norm(e.localName === "input" && ["button", "submit", "reset"].includes(e.type) ? e.value : e.innerText))]));
	const inner = xs => xs.filter(e => !xs.some(x => x !== e && e.contains(x)));
	const same = e => text.get(e) === fold(want), has = e => text.get(e).includes(fold(want));
	const shown = all.filter(e => !e.checkVisibility || e.checkVisibility());
	const tiers = prefer ? [[shown, same], [shown, has], [all, same], [all, has]] : [[all, same], [all, has]];
	for (const [xs, f] of tiers) {
		const hit = inner(xs.filter(f));
		if (hit.length) return hit;
	}
	return [];
})`

func (t target) call() string { return t.js(true) }

// all は、当てはまる要素を見えているかにかかわらず選ぶ JavaScript(隠れるのを待つとき)。
func (t target) all() string { return t.js(false) }

func (t target) js(prefer bool) string {
	k, _ := json.Marshal(t.kind)
	q, _ := json.Marshal(t.q)
	return fmt.Sprintf("%s(%s, %s, %t)", findJS, k, q, prefer)
}

// one は、当てはまる最初の要素を指す chromedp のセレクタ。
func (t target) one() chromedp.JSPath { return chromedp.JSPath(t.call() + "[0] ?? null") }

// eachJS は、当てはまるすべての要素について式 expr(要素は e)の値を集める JavaScript。
func (t target) eachJS(expr string) string {
	return fmt.Sprintf("%s.map(e => %s)", t.call(), expr)
}

func (t target) String() string { return t.raw }

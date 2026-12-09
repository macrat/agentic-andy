package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/macrat/agentic-andy/internal/engine"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

// ページに働きかける操作。クリック・キー・チェック・選択はフォームの送信やページの移動になることがあるので、
// 送信として記録し、始まったページの読み込みが終わるまで待つ。

// dialogArgs は、操作で出たダイアログ(alert・confirm・prompt)への答え方。
var dialogArgs = []ArgSpec{
	{Name: "dialog", Type: TString, Literal: true,
		Doc: `この操作でダイアログが出たときの答え。"accept"(OK)か "dismiss"(キャンセル。既定)`},
	{Name: "dialog_text", Type: TString, Doc: "prompt のダイアログに入れる文字"},
}

// dialogResult は、ダイアログを出しうる操作の結果: 出たダイアログのメッセージ(出なければ null)。
var dialogResult = Union(TString, TNull)

func analyzeDialog(c *OpCheck) *Type {
	if d, ok := c.LitString("dialog"); c.Has("dialog") && (!ok || (d != "accept" && d != "dismiss")) {
		c.Errorf(`dialog は "accept" か "dismiss" にしてください`)
	}
	sendToPage(c, c.Arg("dialog_text"))
	readFromPage(c, dialogResult)
	return dialogResult
}

func dialogAnswerOf(args map[string]any) dialogAnswer {
	d, _ := args["dialog"].(string)
	text, _ := args["dialog_text"].(string)
	return dialogAnswer{accept: d == "accept", text: text}
}

// act は、find(ページを変えない下調べ。nil でもよい)のあとでページへの働きかけ send をして、
// ページの読み込みとダイアログを待つ。働きかける前に送ったことを記録する。
// 出たダイアログのメッセージを返す(なければ nil)。
func act(ctx context.Context, c *engine.Call, s *session, args map[string]any, find, send chromedp.Action[chromedp.Void], what string) (any, error) {
	origin, err := s.origin(ctx)
	if err != nil {
		return nil, err
	}
	s.answerDialogs(dialogAnswerOf(args))
	err = s.runSettled(ctx, find, send, func() { c.Sent(origin, what) })
	dialogs := s.takeDialogs()
	for _, d := range dialogs {
		answer := "キャンセルしました"
		switch {
		case d.Type == page.DialogTypeAlert:
			answer = "OK しました" // 知らせるだけのダイアログは、閉じるしかない
		case dialogAnswerOf(args).accept:
			answer = "OK しました"
		}
		c.Log("ダイアログ「"+d.Message+"」に"+answer, nil)
	}
	if err != nil {
		return nil, err
	}
	if len(dialogs) == 0 {
		return nil, nil
	}
	return dialogs[0].Message, nil
}

var mouseButtons = map[string]input.MouseButton{"left": input.MouseButtonLeft, "right": input.MouseButtonRight, "middle": input.MouseButtonMiddle}

var click = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.click",
		Summary: "要素をクリックする。フォームの送信になることがあるので、送信として記録する。出たダイアログのメッセージを返す",
		Output:  dialogResult,
		Doc: `button は "left"(既定)・"right"・"middle"、count は 2 でダブルクリック。` +
			`modifiers は押したままにするキーの配列(Shift・Control・Alt・Meta・ControlOrMeta)。`,
		Args: append([]ArgSpec{selectorArg,
			{Name: "button", Type: TString, Literal: true},
			{Name: "count", Type: TNumber, Literal: true},
			{Name: "modifiers", Type: TArray(TString), Literal: true}}, dialogArgs...),
		Analyze: func(c *OpCheck) *Type {
			if b, _ := c.LitString("button"); c.Has("button") && mouseButtons[b] == "" {
				c.Errorf(`button は "left"・"right"・"middle" のどれかにしてください`)
			}
			if n, ok := c.Lit("count").(float64); c.Has("count") && (!ok || (n != 1 && n != 2)) {
				c.Errorf("count は 1 か 2 にしてください")
			}
			if _, err := clickModifiers(c.Lit("modifiers")); err != nil {
				c.Errorf("%v", err)
			}
			sendToPage(c, c.Arg("selector"))
			return analyzeDialog(c)
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		opts := []chromedp.MouseOption{}
		if b, ok := args["button"].(string); ok {
			opts = append(opts, chromedp.ButtonType(mouseButtons[b]))
		}
		if n, ok := args["count"].(float64); ok {
			opts = append(opts, chromedp.ClickCount(int(n)))
		}
		mods, err := clickModifiers(args["modifiers"])
		if err != nil {
			return nil, err
		}
		if mods != 0 {
			opts = append(opts, chromedp.ButtonModifiers(mods))
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		find, send := clickOn(sel, opts...)
		return act(ctx, c, s, args, find, send, "クリック: "+sel.String())
	},
}

// clickOn は、見えている要素を探す find と、それをクリックする send。
// 先にマウスを要素の上に動かしてから、要素の位置を測り直して押す。マウスが離れると閉じるメニューのように、
// マウスの位置でページの配置が変わっても、要素を押せるようにする。
func clickOn(sel target, opts ...chromedp.MouseOption) (find, send chromedp.Action[chromedp.Void]) {
	var node *chromedp.Node
	find = chromedp.QueryAfter(sel.one(), func(ctx context.Context, t *chromedp.Target, nodes []*chromedp.Node) (chromedp.Void, error) {
		node = nodes[0]
		return chromedp.Void{}, nil
	}, chromedp.NodeVisible)
	send = chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		if err := moveOnto(ctx, t, node); err != nil {
			return err
		}
		_, err := chromedp.MouseClickNode(node, opts...)(ctx, t)
		return err
	})
	return find, send
}

// moveOnto は要素を画面に入れ、マウスを要素の中心に動かす。
func moveOnto(ctx context.Context, t *chromedp.Target, node *chromedp.Node) error {
	if _, err := chromedp.ScrollIntoView(chromedp.NodeIDs{node.NodeID})(ctx, t); err != nil {
		return err
	}
	box, err := chromedp.Dimensions(chromedp.NodeIDs{node.NodeID})(ctx, t)
	if err != nil {
		return err
	}
	q := box.Content
	x, y := (q[0]+q[2]+q[4]+q[6])/4, (q[1]+q[3]+q[5]+q[7])/4
	_, err = chromedp.MouseEvent(input.DispatchMouseEventTypeMouseMoved, x, y)(ctx, t)
	return err
}

func clickModifiers(v any) (chromedp.Modifier, error) {
	if v == nil {
		return 0, nil
	}
	names, ok := engine.StringList(v)
	if !ok {
		return 0, errors.New("modifiers はキーの名前の配列にしてください")
	}
	var m chromedp.Modifier
	for _, n := range names {
		k, err := parseKey(n + "+a")
		if err != nil || len(k.mods) != 1 {
			return 0, fmt.Errorf("modifiers の %q は押したままにできるキー(Shift・Control・Alt・Meta・ControlOrMeta)ではありません", n)
		}
		m |= modifierKeys[k.mods[0]].bit
	}
	return m, nil
}

var press = &engine.Op{
	OpSpec: &OpSpec{
		Name: "browser.press",
		Summary: `キーを押す。"Enter"・"Control+A"・"ControlOrMeta+V"・"Shift+Tab" のように組み合わせも書ける。` +
			"フォームの送信になることがあるので、送信として記録する。出たダイアログのメッセージを返す",
		Output: dialogResult,
		Doc: "key はキーの名前(Enter・Tab・Escape・Backspace・Delete・Space・ArrowUp などの矢印・Home・End・PageUp・PageDown・F1〜F12)か 1 文字で、" +
			"前に + でつないで押したままにするキー(Shift・Control・Alt・Meta・ControlOrMeta)を書ける。" +
			"ControlOrMeta は Windows と Linux では Control、macOS では Meta(⌘)。selector を渡すとその要素で、省略すると今の入力欄で押す。",
		Args: append([]ArgSpec{{Name: "selector", Type: TString, Doc: selectorArg.Doc},
			{Name: "key", Type: TString, Required: true, Literal: true}}, dialogArgs...),
		Analyze: func(c *OpCheck) *Type {
			if k, ok := c.LitString("key"); ok {
				if _, err := parseKey(k); err != nil {
					c.Errorf("%v", err)
				}
			}
			sendToPage(c, c.Arg("selector"))
			return analyzeDialog(c)
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		name, _ := engine.ArgString(args, "key")
		key, err := parseKey(name)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		var find chromedp.Action[chromedp.Void]
		what := name + " キー"
		if _, ok := args["selector"]; ok {
			sel, err := selector(args)
			if err != nil {
				return nil, err
			}
			find = focus(sel)
			what += ": " + sel.String()
		}
		return act(ctx, c, s, args, find, key.press(), what)
	},
}

// focus は要素に入力の場所を移す。すでに入力の場所なら移さない
// (移すと選んでいた範囲が外れ、全選択してから入れ直すような操作ができない)。
// 別の iframe に入力の場所があれば、その文書の activeElement のままでもキーは届かないので移す。
func focus(sel target) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		if _, err := chromedp.WaitVisible(sel.one())(ctx, t); err != nil {
			return err
		}
		ok, err := chromedp.Evaluate[bool](fmt.Sprintf(`(e => {
			const d = e.ownerDocument;
			if (d.activeElement !== e || !d.hasFocus()) e.focus();
			return d.activeElement === e;
		})(%s)`, sel.one()))(ctx, t)
		if err == nil && !ok {
			err = fmt.Errorf("%s は入力の場所にできない要素です(入力欄やボタンなどを指すか、selector を省いて今の入力の場所で押してください)", sel)
		}
		return err
	})
}

var hover = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.hover",
		Summary: "要素の上にマウスを置く。マウスを置くと開くメニューなどに使う",
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("selector"))
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		return nil, s.run(ctx, chromedp.QueryAfter(sel.one(), func(ctx context.Context, t *chromedp.Target, nodes []*chromedp.Node) (chromedp.Void, error) {
			return chromedp.Void{}, moveOnto(ctx, t, nodes[0])
		}, chromedp.NodeVisible))
	},
}

var check = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.check",
		Summary: "チェックボックスやラジオボタンを、checked(既定は真)の状態にする。すでにその状態なら何もしない。変えたときは送信として記録する",
		Doc: `selector はチェックボックスそのものか、そのラベル(例: "text=同意する")。` +
			"ラジオボタンは checked: false で外せない(ほかの選択肢を選んで外す)。押してもチェックが変わらなければ失敗する。",
		Args: []ArgSpec{selectorArg, {Name: "checked", Type: TBool, Literal: true}},
		Analyze: func(c *OpCheck) *Type {
			sendToPage(c, c.Arg("selector"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		want := true
		if v, ok := args["checked"].(bool); ok {
			want = v
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		if err := s.run(ctx, chromedp.WaitVisible(sel.one())); err != nil {
			return nil, err
		}
		// ラベル(かその中の文字)を指したときは、そのラベルの入力欄を使う。
		box := chromedp.JSPath(fmt.Sprintf("(e => !e || e.localName === 'input' ? e : (e.closest('label')?.control ?? e))(%s)", sel.one()))
		state, err := runValue(ctx, s, chromedp.Evaluate[any](fmt.Sprintf("(b => b?.type === 'checkbox' || b?.type === 'radio' ? b.checked : null)(%s)", box)))
		if err != nil {
			return nil, err
		}
		if _, ok := state.(bool); !ok {
			return nil, fmt.Errorf("%s はチェックボックスかラジオボタンではありません", sel)
		}
		if state == want {
			return nil, nil
		}
		// ラベルはそのものを押す(見た目を作り込んだサイトでは、チェックボックスが隠れていてラベルしか押せない)。
		find, send := clickOn(sel)
		if _, err := act(ctx, c, s, nil, find, send, fmt.Sprintf("チェックを%s: %s", map[bool]string{true: "入れる", false: "外す"}[want], sel)); err != nil {
			return nil, err
		}
		// 選んでいるラジオボタンは、押しても外れない。ページの処理で戻されることもある。
		// 押してページが移ったとき(要素がもうないとき)は、確かめられないので押せたとみなす。
		if after, err := runValue(ctx, s, chromedp.Evaluate[any](fmt.Sprintf("(%s)?.checked", box))); err != nil {
			return nil, err
		} else if after != nil && after != want {
			return nil, fmt.Errorf("%s を押しましたが、チェックが%s", sel, map[bool]string{true: "入りませんでした", false: "外れませんでした(ラジオボタンは、ほかの選択肢を選んで外します)"}[want])
		}
		return nil, nil
	},
}

var selectOption = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.select",
		Summary: "選択欄(select)の選択肢を、value か、画面に出ている文字の label で選ぶ",
		Args:    []ArgSpec{selectorArg, {Name: "value", Type: TString, Doc: "option の value"}, {Name: "label", Type: TString, Doc: "option の画面に出ている文字"}},
		Analyze: func(c *OpCheck) *Type {
			if c.Has("value") == c.Has("label") {
				c.Errorf("value か label のどちらか一方を渡してください")
			}
			sendToPage(c, c.Arg("selector"), c.Arg("value"), c.Arg("label"))
			return nil
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		by, want := "value", args["value"]
		if want == nil {
			by, want = "label", args["label"]
		}
		w, ok := want.(string)
		if !ok {
			return nil, errors.New("value か label のどちらか一方を渡してください")
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		// 見た目を作り込んだ選択欄では、元の select が隠れているので、表示を待たない。
		if err := s.run(ctx, chromedp.WaitReady(sel.one())); err != nil {
			return nil, err
		}
		q, _ := json.Marshal(w)
		// 人が選んだときと同じく input と change を起こし、ページの処理(絞り込みや送信)を動かす。
		// apply が偽なら選ばずに、選べるかだけを確かめる。
		choose := func(apply bool) chromedp.Action[chromedp.Void] {
			js := fmt.Sprintf(`((e, by, want, apply) => {
				if (!e || e.localName !== "select") return "notselect";
				const norm = s => s.replace(/\s+/g, " ").trim();
				const o = Array.from(e.options).find(o => by === "value" ? o.value === want : norm(o.text) === norm(want));
				if (!o) return "nooption";
				if (apply && !o.selected) {
					o.selected = true;
					const Ev = e.ownerDocument.defaultView.Event;
					e.dispatchEvent(new Ev("input", {bubbles: true}));
					e.dispatchEvent(new Ev("change", {bubbles: true}));
				}
				return "ok";
			})(%s, %q, %s, %t)`, sel.one(), by, q, apply)
			return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				res, err := chromedp.Evaluate[string](js)(ctx, t)
				switch {
				case err != nil:
					return err
				case res == "notselect":
					return fmt.Errorf("%s は選択欄(select)ではありません", sel)
				case res == "nooption":
					return fmt.Errorf("%s に %s が %q の選択肢がありません", sel, by, w)
				}
				return nil
			})
		}
		// 選べないときは、送ったことにせずステップのエラーにする(直して再開すると、もう一度選ぶ)。
		_, err = act(ctx, c, s, nil, choose(false), choose(true), fmt.Sprintf("選ぶ: %s(%s %s)", sel, by, w))
		return nil, err
	},
}

var table = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.table",
		Summary: "表(table)を、見出しの文字をキーにしたオブジェクトの配列で読む。見出しがない表では列の番号(\"1\" から)をキーにする",
		Output:  TArray(TMap(TString)),
		Args:    []ArgSpec{selectorArg},
		Analyze: func(c *OpCheck) *Type {
			t := TArray(TMap(TString))
			readFromPage(c, t)
			return t
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		if err := s.run(ctx, chromedp.WaitVisible(sel.one())); err != nil {
			return nil, err
		}
		js := fmt.Sprintf(`((t) => {
			if (!t || t.localName !== "table") return null;
			const norm = s => s.replace(/\s+/g, " ").trim();
			const rows = Array.from(t.rows);
			const headRow = rows.find(r => r.cells.length > 0 && Array.from(r.cells).every(c => c.localName === "th"));
			// 列の名前は見出しの文字(空なら列の番号)。同じ名前は後ろのものに _ を足して分ける(csv.read と同じ)。
			const used = new Set();
			const unique = k => { while (used.has(k)) k += "_"; used.add(k); return k; };
			const head = headRow ? Array.from(headRow.cells).map((c, i) => unique(norm(c.innerText) || String(i + 1))) : [];
			const body = rows.filter(r => r !== headRow && r.cells.length > 0);
			const width = body.reduce((m, r) => Math.max(m, r.cells.length), 0);
			for (let i = head.length; i < width; i++) head.push(unique(String(i + 1)));
			return body.map(r => Object.fromEntries(Array.from(r.cells).map((c, i) => [head[i], norm(c.innerText)])));
		})(%s)`, sel.one())
		v, err := runValue(ctx, s, chromedp.Evaluate[[]any](js))
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, fmt.Errorf("%s は表(table)ではありません", sel)
		}
		return v, nil
	},
}

var wait = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "browser.wait",
		Summary: `要素が表示されるか、state が "hidden" なら消えるまで待つ`,
		Doc: "timeout は待つ秒数の上限(既定 30)。上限まで待っても変わらなければ失敗する。読み込み中の表示が消えるのを待つときは state を \"hidden\" にする。" +
			"要素がないこともあるページでは、待たずに browser.texts などで数を調べる。",
		Args: []ArgSpec{selectorArg, {Name: "state", Type: TString, Literal: true, Doc: `"visible"(既定)か "hidden"`},
			{Name: "timeout", Type: TNumber}},
		Analyze: func(c *OpCheck) *Type {
			if st, ok := c.LitString("state"); c.Has("state") && (!ok || (st != "visible" && st != "hidden")) {
				c.Errorf(`state は "visible" か "hidden" にしてください`)
			}
			onPage(c)
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		sel, err := selector(args)
		if err != nil {
			return nil, err
		}
		hidden := args["state"] == "hidden"
		limit := opTimeout
		if n, ok := args["timeout"].(float64); ok {
			if n <= 0 {
				return nil, errors.New("timeout は正の秒数にしてください")
			}
			limit = time.Duration(n * float64(time.Second))
		}
		s, err := opened(c)
		if err != nil {
			return nil, err
		}
		// 表示を待つときは、働きかける要素を選ぶのと同じく、見えているものを先に選ぶ。
		found := sel.call()
		if hidden {
			found = sel.all()
		}
		js := fmt.Sprintf(`%s.some(e => !e.checkVisibility || e.checkVisibility())`, found)
		deadline := time.Now().Add(limit)
		for {
			if err := s.explain(nil); err != nil {
				return nil, err
			}
			// ページの移動中は調べられないことがあるので、ページの中で起きたエラーでなければ、まだとみなして待ち続ける。
			tctx, cancel := s.opContext(ctx)
			tctx, cancelWait := context.WithDeadline(tctx, deadline.Add(time.Second)) // 1 回の確かめで、待つ時間を大きく越えない
			shown, err := chromedp.Run(tctx, chromedp.Evaluate[bool](js))
			cancelWait()
			cancel()
			if err == nil && shown != hidden {
				return nil, nil
			}
			if exc := (*chromedp.ExceptionError)(nil); errors.As(err, &exc) { // セレクタのまちがいなど、待っても変わらないエラー
				return nil, s.explain(err)
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if time.Now().After(deadline) {
				msg := fmt.Sprintf("%s 待っても %s が%s", limit, sel, map[bool]string{false: "表示されませんでした", true: "消えませんでした"}[hidden])
				if err != nil {
					return nil, fmt.Errorf("%s: %w", msg, err)
				}
				return nil, errors.New(msg)
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	},
}

// historyOp は、履歴を offset だけ移動して(0 なら読み込み直して)読み込みを待ち、移動した先のページの URL と
// タイトルを返す操作を作る。フォームを送った結果のページを読み込み直すと送信をやり直すので、そうなるときは止めてエラーにする。
// 同じページの中の移動(#... や、ページの JavaScript が足した履歴)は、読み込みを待たない(runSettled)。
func historyOp(name, summary string, offset int64) *engine.Op {
	return &engine.Op{
		OpSpec: &OpSpec{
			Name:    name,
			Summary: summary,
			Output:  pageInfo,
			Analyze: func(c *OpCheck) *Type {
				readFromPage(c, pageInfo)
				return pageInfo
			},
		},
		Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
			s, err := opened(c)
			if err != nil {
				return nil, err
			}
			step := chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
				if offset == 0 {
					_, err := cdp.Call(ctx, t, page.Reload, page.ReloadParams{})
					return err
				}
				h, err := cdp.Call(ctx, t, page.GetNavigationHistory, cdp.Empty{})
				if err != nil {
					return err
				}
				i := h.CurrentIndex + offset
				if i < 0 || i >= int64(len(h.Entries)) {
					return errors.New(map[bool]string{true: "戻るページがありません", false: "進むページがありません"}[offset < 0])
				}
				_, err = cdp.Call(ctx, t, page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{EntryID: h.Entries[i].ID})
				return err
			})
			if err := s.withoutResend(ctx, offset, func() error { return s.runSettled(ctx, nil, step, func() {}) }); err != nil {
				return nil, err
			}
			return info(ctx, s)
		},
	}
}

var (
	back    = historyOp("browser.back", "前のページに戻る", -1)
	forward = historyOp("browser.forward", "戻る前のページに進む", 1)
	reload  = historyOp("browser.reload", "ページを読み込み直す", 0)
)

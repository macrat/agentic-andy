package browser

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// namedKeys は、名前で書けるキー。名前は Playwright と同じく KeyboardEvent.key の値。
var namedKeys = map[string]string{
	"Enter": kb.Enter, "Tab": kb.Tab, "Escape": kb.Escape, "Backspace": kb.Backspace, "Delete": kb.Delete,
	"Space": " ", "Insert": kb.Insert, "Home": kb.Home, "End": kb.End, "PageUp": kb.PageUp, "PageDown": kb.PageDown,
	"ArrowUp": kb.ArrowUp, "ArrowDown": kb.ArrowDown, "ArrowLeft": kb.ArrowLeft, "ArrowRight": kb.ArrowRight,
	"ContextMenu": kb.ContextMenu,
	"F1":          kb.F1, "F2": kb.F2, "F3": kb.F3, "F4": kb.F4, "F5": kb.F5, "F6": kb.F6,
	"F7": kb.F7, "F8": kb.F8, "F9": kb.F9, "F10": kb.F10, "F11": kb.F11, "F12": kb.F12,
}

// modifierKeys は、組み合わせで押したままにするキー。ControlOrMeta は macOS では Meta、ほかでは Control。
var modifierKeys = map[string]struct {
	key string
	bit kb.Modifier
}{
	"Shift": {kb.Shift, kb.ModifierShift}, "Control": {kb.Control, kb.ModifierCtrl},
	"Alt": {kb.Alt, kb.ModifierAlt}, "Meta": {kb.Meta, kb.ModifierMeta},
}

// macCommands は、macOS で編集のショートカットに当たる Chrome のコマンド。
// macOS の Chrome は、キーの合成だけでは全選択や貼り付けをしない。
var macCommands = map[string]string{"a": "selectAll", "c": "copy", "x": "cut", "v": "paste", "z": "undo"}

// keyCombo は "Control+Shift+T" のようなキーの組み合わせ。
type keyCombo struct {
	name string
	mods []string
	key  rune
}

// parseKey は、Playwright と同じ書き方のキーの組み合わせを読む。
// 最後がキー(名前、1 文字、KeyA や Digit1)で、その前が押したままにするキー。
func parseKey(s string) (keyCombo, error) {
	k := keyCombo{name: s}
	parts := strings.Split(s, "+")
	// "+" や "Control++" のように + そのものを押すとき。
	switch {
	case s == "+":
		parts = []string{"+"}
	case len(s) > 2 && strings.HasSuffix(s, "++"):
		parts = append(strings.Split(strings.TrimSuffix(s, "++"), "+"), "+")
	}
	for _, m := range parts[:len(parts)-1] {
		m = controlOrMeta(m)
		if _, ok := modifierKeys[m]; !ok {
			return k, fmt.Errorf("キー %q: %q は押したままにできるキー(Shift・Control・Alt・Meta・ControlOrMeta)ではありません", s, m)
		}
		k.mods = append(k.mods, m)
	}
	last := controlOrMeta(parts[len(parts)-1])
	switch {
	case namedKeys[last] != "":
		k.key, _ = utf8.DecodeRuneInString(namedKeys[last])
	case modifierKeys[last].key != "":
		k.key, _ = utf8.DecodeRuneInString(modifierKeys[last].key)
	case utf8.RuneCountInString(last) == 1:
		k.key, _ = utf8.DecodeRuneInString(last)
	case len(last) == 4 && strings.HasPrefix(last, "Key") && last[3] >= 'A' && last[3] <= 'Z':
		k.key = rune(last[3]) // Shift を押したままなら大文字
		if !slices.Contains(k.mods, "Shift") {
			k.key += 'a' - 'A'
		}
	case len(last) == 6 && strings.HasPrefix(last, "Digit") && last[5] >= '0' && last[5] <= '9':
		k.key = rune(last[5])
	default:
		return k, fmt.Errorf("キー %q: %q は押せるキーではありません(Enter・Tab・ArrowDown・F5 などの名前か、1 文字)", s, last)
	}
	// "Control+A" の A はキーの名前として読み、Shift を押したことにはしない(Playwright と同じ)。
	if len(k.mods) > 0 && !slices.Contains(k.mods, "Shift") && k.key >= 'A' && k.key <= 'Z' {
		k.key += 'a' - 'A'
	}
	return k, nil
}

// controlOrMeta は、ControlOrMeta を、macOS では Meta、ほかでは Control にする。
func controlOrMeta(m string) string {
	if m != "ControlOrMeta" {
		return m
	} else if runtime.GOOS == "darwin" {
		return "Meta"
	}
	return "Control"
}

// press は、押したままにするキーを順に押し、キーを押して離し、押したままのキーを逆の順に離す。
func (k keyCombo) press() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		send := func(p *input.DispatchKeyEventParams) error {
			_, err := cdp.Call(ctx, t, input.DispatchKeyEvent, *p)
			return err
		}
		var held kb.Modifier
		for _, m := range k.mods {
			held |= modifierKeys[m].bit
			down := kb.Encode([]rune(modifierKeys[m].key)[0])[0]
			down.Modifiers = int64(held)
			if err := send(down); err != nil {
				return err
			}
		}
		shortcut := held&^kb.ModifierShift != 0
		for _, e := range kb.Encode(k.key) {
			e.Modifiers |= int64(held)
			if shortcut {
				// Ctrl などを押したままのときは文字を入れない(ブラウザと同じ)。
				if e.Type == kb.KeyChar {
					continue
				}
				if e.Type == kb.KeyDown {
					e.Type, e.Text, e.UnmodifiedText = kb.KeyRawDown, "", ""
					if cmd := macCommands[string(k.key)]; cmd != "" && runtime.GOOS == "darwin" && held&kb.ModifierMeta != 0 {
						e.Commands = []string{cmd}
					}
				}
			}
			if err := send(e); err != nil {
				return err
			}
		}
		for i := len(k.mods) - 1; i >= 0; i-- {
			m := k.mods[i]
			held &^= modifierKeys[m].bit
			enc := kb.Encode([]rune(modifierKeys[m].key)[0])
			up := enc[len(enc)-1]
			up.Modifiers = int64(held)
			if err := send(up); err != nil {
				return err
			}
		}
		return nil
	})
}

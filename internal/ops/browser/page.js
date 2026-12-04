// ブラウザの操作がページの中で動かす関数。ページのスクリプトから触れない分離された世界に置く。kind で何をするかを選ぶ。
//
// - read: selector に一致したすべての要素の、value という名前の属性(value が null ならテキスト)を { values } で返す。
// - click: selector に一致したただ 1 つの要素が見えていて、有効で、ほかの要素に覆われていなければ、その位置を { rect } で返す。
// - fill: selector に一致したただ 1 つの要素が見えていて、有効で、書き換えられれば、ページのオリジンを { origin } で返す。
//   value が null でなければ、ページのオリジンが origin のときに限り value を入力する。
//
// まだ操作できないときは { wait: 理由 } を返し、呼ぶ側が待って呼び直す。待っても変わらない誤りは { error: 理由 } を返す。
(kind, selector, value, origin) => {
  let found;
  try {
    found = document.querySelectorAll(selector);
  } catch {
    return { error: `CSS セレクタとして読めません: ${selector}` };
  }
  if (kind === "read") {
    return { values: Array.from(found, (e) => value === null ? e.innerText : e.getAttribute(value)) };
  }

  if (found.length !== 1) {
    return { wait: found.length === 0 ? "一致する要素がありません" : `${found.length} 個の要素に一致します` };
  }
  const el = found[0];
  const field = el instanceof HTMLTextAreaElement || el instanceof HTMLInputElement &&
      !["checkbox", "radio", "file", "submit", "button", "reset", "image", "hidden", "range", "color"].includes(el.type);
  if (kind === "fill" && !field && !el.isContentEditable) {
    return { error: `文字を入力できる要素ではありません: ${selector}` };
  }

  el.scrollIntoViewIfNeeded(true);
  const r = el.getBoundingClientRect();
  if (r.width === 0 || r.height === 0 || !el.checkVisibility({ visibilityProperty: true, checkVisibilityCSS: true })) {
    return { wait: "見えていません" };
  }
  if (el.matches(":disabled") || el.getAttribute("aria-disabled") === "true") {
    return { wait: "無効になっています" };
  }

  if (kind === "click") {
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    if (hit === null || !el.contains(hit)) {
      return { wait: `ほかの要素に覆われています: ${hit === null ? "画面の外" : hit.outerHTML.slice(0, 100)}` };
    }
    return { rect: [r.left, r.top, r.width, r.height] };
  }

  if (field && el.readOnly) {
    return { wait: "読み取り専用です" };
  }
  if (value === null) {
    return { origin: window.origin };
  }
  if (window.origin !== origin) {
    return { error: `ページのオリジンが ${origin} から ${window.origin} に変わったので入力しません` };
  }

  // 人が打ったときと同じく input イベントが起きるように、選んでから差し替える。
  // 日付のように文字を選べない欄は、値を直に入れてイベントを送る。
  el.focus();
  const selectable = !field || el.selectionStart !== null;
  if (!field) {
    getSelection().selectAllChildren(el);
  } else if (selectable) {
    el.select();
  }
  if (selectable && document.activeElement === el) {
    document.execCommand(value === "" ? "delete" : "insertText", false, value);
  }
  if (field && el.value !== value) {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value").set.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
    el.dispatchEvent(new Event("change", { bubbles: true }));
    if (el.value !== value) {
      return { error: `入力した値になりませんでした: ${selector}` };
    }
  }
  return {};
}

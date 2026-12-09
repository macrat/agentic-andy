import { expect, test, type Page } from "@playwright/test";
import { installMock } from "./mock";

async function open(page: Page, opts: { setupNeeded?: boolean; chatSeen?: number } = {}, hash = "") {
  await page.addInitScript(installMock, opts);
  await page.goto("/" + hash);
}

const calls = (page: Page) => page.evaluate(() => (window as any).__mock.calls); // eslint-disable-line @typescript-eslint/no-explicit-any

test("初回セットアップを終えるとチャットへ進む", async ({ page }) => {
  await open(page, { setupNeeded: true });
  await page.getByLabel("API キー").fill("sk-test");
  await page.getByLabel("モデル").fill("m1");
  await page.getByRole("button", { name: "始める" }).click();
  await expect(page.getByPlaceholder(/依頼を書く/)).toBeVisible();
  const [[, settings, keys]] = await calls(page);
  expect(settings.coordinator).toBe("openai/m1");
  expect(keys).toEqual({ openai: "sk-test" });
});

test("初回セットアップで保存できたがつながらなければ、エラーを見せて、直すかこのまま進むかを選べる", async ({ page }) => {
  await open(page, { setupNeeded: true });
  await page.getByLabel("API キー").fill("bad");
  await page.getByLabel("モデル").fill("m1");
  await page.getByRole("button", { name: "始める" }).click();
  await expect(page.getByText(/つながりません/)).toBeVisible();
  await page.getByRole("button", { name: "このまま進む" }).click();
  await expect(page.getByPlaceholder(/依頼を書く/)).toBeVisible();
});

test("チャットで依頼を送ると答えが出る", async ({ page }) => {
  await open(page);
  await page.getByPlaceholder(/依頼を書く/).fill("毎週月曜にまとめて");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  await expect(page.getByText("了解しました。")).toBeVisible();
  await expect(page.locator(".msg.coordinator strong", { hasText: "変更" })).toBeVisible();
});

test("チャットで送っている間は書き換えさせず、送り終えたら消す", async ({ page }) => {
  await open(page);
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.sendGate = new Promise((resolve) => { m.openGate = resolve; });
  });
  const box = page.getByPlaceholder(/依頼を書く/);
  await box.fill("1 つ目");
  await box.press("Enter");
  await expect(box).toHaveAttribute("readonly", "");
  await page.evaluate(() => { (window as any).__mock.openGate(); }); // eslint-disable-line @typescript-eslint/no-explicit-any
  await expect(page.getByText("了解しました。")).toBeVisible();
  await expect(box).toHaveValue("");
  await expect(box).not.toHaveAttribute("readonly", "");
});

test("承認カードは読むもの・送るもの・変わったところを示し、承認できる", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").first();
  await expect(card.getByText("LLM(接続 openai)")).toBeVisible();
  await expect(card.getByText("出どころ: 秘密情報 https://example.com password")).toBeVisible();
  await expect(card.locator(".df-row.changed")).toHaveCount(1);
  await expect(card.getByText("1 日に 10 件まで")).toBeVisible();
  await expect(card.getByText("毎日 9:00")).toBeVisible();
  await card.getByRole("button", { name: "シナリオのフロー" }).click();
  await expect(card.locator(".flow-node[data-step=send]")).toBeVisible();
  await card.getByRole("button", { name: "承認", exact: true }).click();
  await expect(card.getByText("承認しました")).toBeVisible();
  expect(await calls(page)).toContainEqual(["Decide", "a1", "approve"]);
});

test("承認するバージョンを読めない承認カードは、エラーを出して承認させず、キャンセルはできる", async ({ page }) => {
  await page.addInitScript(installMock, {});
  await page.addInitScript(() => {
    const s = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    delete s.approvals.a1.version;
    s.approvals.a1.problem = "承認するバージョン 2 を読めません: 壊れています";
  });
  await page.goto("/");
  const card = page.locator(".card.approval").first();
  await expect(card.getByText("承認するバージョン 2 を読めません: 壊れています")).toBeVisible();
  await expect(card.getByRole("button", { name: "承認", exact: true })).toBeDisabled();
  await card.getByRole("button", { name: "キャンセル" }).click();
  await expect(card.getByText(/キャンセル/).last()).toBeVisible();
});

test("単発実行の承認カードは 3 つのボタンを持つ", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").nth(1);
  await expect(card.getByText("目的: ページの見出しを読む")).toBeVisible();
  await card.getByRole("button", { name: "常に承認" }).click();
  expect(await calls(page)).toContainEqual(["Decide", "a2", "always"]);
});

test("単発実行の承認カードでシナリオを直すと、直したもので承認する", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").nth(1);
  await card.getByRole("button", { name: "シナリオのフロー" }).click();
  await card.locator(".flow > .flow-block > .flow-add").click();
  await expect(card.getByText("直したシナリオで承認します。")).toBeVisible();
  await card.getByRole("button", { name: "一度だけ承認" }).click();
  const decide = (await calls(page)).find((c: unknown[]) => c[0] === "Decide" && c[1] === "a2");
  expect(JSON.parse(decide[3]).steps.at(-1)).toMatchObject({ set: {} });
});

test("単発実行の承認カードは、決めたことをしている途中は押させず、できずに承認待ちに戻ったら直しかけのものを残す", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").nth(1);
  await card.getByRole("button", { name: "シナリオのフロー" }).click();
  await card.locator(".flow > .flow-block > .flow-add").click();
  await expect(card.getByText("直したシナリオで承認します。")).toBeVisible();
  const set = (status: string, deciding: boolean) => page.evaluate(([status, deciding]) => {
    const w = window as any; // eslint-disable-line @typescript-eslint/no-explicit-any
    Object.assign(w.__mock.approvals.a2, { status, deciding });
    w.__andyEmit("chat");
  }, [status, deciding] as const);
  await set("approved", true);
  await expect(card.getByText("決めたことをしています…")).toBeVisible();
  await expect(card.getByRole("button", { name: "一度だけ承認" })).toHaveCount(0);
  await set("pending", false);
  await expect(card.getByText("直したシナリオで承認します。")).toBeVisible();
  await expect(card.getByRole("button", { name: "一度だけ承認" })).toBeEnabled();
});

test("単発実行の承認カードで直したシナリオにエラーがあれば、ステップの位置に示し、承認できない", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").nth(1);
  await card.getByRole("button", { name: "シナリオのフロー" }).click();
  const node = card.locator(".flow-node").first();
  const id = await node.getAttribute("data-step");
  await node.locator(".flow-head").first().click();
  await card.locator(".step-editor textarea").fill(JSON.stringify({ id, op: "nope" }));
  await card.getByRole("button", { name: "適用" }).click();
  await expect(card.locator(`.flow-node[data-step="${id}"] .flow-error`)).toContainText("操作 nope はありません");
  await expect(card.getByRole("button", { name: "一度だけ承認" })).toBeDisabled();
});

test("タスクの承認カードでシナリオを直すと、人の編集として保存する", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.approval").first();
  await card.getByRole("button", { name: "シナリオのフロー" }).click();
  await card.locator(".flow > .flow-block > .flow-add").click();
  await expect(card.getByRole("button", { name: "承認", exact: true })).toBeDisabled();
  await card.getByRole("button", { name: "直したものを保存" }).click();
  expect((await calls(page)).some((c: unknown[]) => c[0] === "SaveTask")).toBe(true);
});

test("秘密情報の入力カードは値を表示しない", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.secret");
  await card.locator("input[type=password]").fill("s3cret");
  await card.getByRole("button", { name: "保存" }).click();
  await expect(card.getByText("保存しました(値は表示しません)")).toBeVisible();
  await expect(page.getByText("s3cret")).toHaveCount(0);
});

test("失敗カードは原因と送ったものを示し、修正を頼める", async ({ page }) => {
  await open(page);
  const card = page.locator(".card.failure");
  await expect(card.getByText("ボタンの id が変わった")).toBeVisible();
  await expect(card.getByText("ページを開きました")).toBeVisible();
  await card.getByRole("button", { name: "修正" }).click();
  await expect(card.getByText("修正を頼みました")).toBeVisible();
});

test("タスクのフローをその場で直すと、エラーをステップの位置に示し、直せば保存できる", async ({ page }) => {
  await open(page, {}, "#/tasks/t1");
  await expect(page.locator(".task-row.selected")).toContainText("応募の送信");
  await expect(page.locator(".flow-node[data-step=send].stopped")).toBeVisible();
  await page.locator(".flow-node[data-step=open] .flow-head").click();
  await page.locator(".step-editor textarea").fill('{"id": "open", "op": "nope"}');
  await page.getByRole("button", { name: "適用" }).click();
  await expect(page.locator(".flow-node[data-step=open] .flow-error")).toContainText("操作 nope はありません");
  await page.getByRole("button", { name: "保存", exact: true }).click();
  await expect(page.getByText("シナリオにエラーがあるので保存できません。")).toBeVisible();
  await page.locator(".flow-node[data-step=open] .flow-head").click();
  await page.locator(".step-editor textarea").fill('{"id": "open", "op": "browser.open", "args": {"url": "https://example.com/"}}');
  await page.getByRole("button", { name: "適用" }).click();
  await page.getByRole("button", { name: "保存", exact: true }).click();
  await expect(page.getByText("編集中です。")).toHaveCount(0);
  const saved = (await calls(page)).find((c: unknown[]) => c[0] === "SaveTask" && !String(c[3]).includes("nope"));
  expect(JSON.parse(saved[3]).steps[0].args.url).toBe("https://example.com/");
});

test("入れ子のステップを折りたためる", async ({ page }) => {
  await open(page, {}, "#/tasks/t1");
  await expect(page.locator(".flow-node[data-step=send]")).toBeVisible();
  await page.locator(".flow-node[data-step=check] .flow-toggle").first().click();
  await expect(page.locator(".flow-node[data-step=send]")).toHaveCount(0);
});

test("実行の詳細から再開できる", async ({ page }) => {
  await open(page, {}, "#/runs/r1");
  await expect(page.getByText("ステップ send で止まりました: 要素がありません")).toBeVisible();
  await page.getByRole("button", { name: "再開" }).click();
  expect(await calls(page)).toContainEqual(["ResumeRun", "r1"]);
});

test("タスクを見ながら右側でチャットできる", async ({ page }) => {
  await open(page, {}, "#/tasks/t1");
  await page.getByTitle("チャットを右に開く").click();
  await expect(page.locator(".side-chat .card.failure")).toBeVisible();
});

test("見たチャットはデータフォルダに覚え、開き直しても新しい発言としない", async ({ page }) => {
  await open(page, {}, "#/tasks/t1");
  const button = page.getByTitle("チャットを右に開く");
  await expect(button.locator(".dot")).toBeVisible();
  await button.click();
  await page.getByTitle("右のチャットを閉じる").click();
  await expect(button.locator(".dot")).toHaveCount(0);
  const seen = await page.evaluate(() => (window as any).__mock.chatSeen); // eslint-disable-line @typescript-eslint/no-explicit-any
  const last = await page.evaluate(() => (window as any).__mock.chat.at(-1).id); // eslint-disable-line @typescript-eslint/no-explicit-any
  expect(seen).toBe(last);

  const reopened = await page.context().newPage();
  await open(reopened, { chatSeen: last }, "#/tasks/t1");
  await expect(reopened.getByTitle("チャットを右に開く")).toBeVisible();
  await expect(reopened.getByTitle("チャットを右に開く").locator(".dot")).toHaveCount(0);
});

test("タスクを見ているところから新しいタスクを作り始められる", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await open(page, {}, "#/tasks/t1");
  await page.getByTitle("新しいタスク").click();
  await expect(page.getByRole("button", { name: "保存" })).toBeVisible();
  expect(errors).toEqual([]);
});

test("新しいタスクを保存すると、そのタスクの画面に移る", async ({ page }) => {
  const errors: string[] = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await open(page, {}, "#/tasks/new");
  await page.getByPlaceholder("タイトル").fill("新しい仕事");
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page).toHaveURL(/#\/tasks\/t2$/);
  await expect(page.getByPlaceholder("タイトル")).toHaveValue("新しい仕事");
  expect(errors).toEqual([]);
});

test("動いているバージョンを読めないタスクは、その場で直させない", async ({ page }) => {
  await page.addInitScript(installMock, {});
  await page.addInitScript(() => {
    const t = (window as any).__mock.tasks[0]; // eslint-disable-line @typescript-eslint/no-explicit-any
    t.active = { ...t.active, triggers: [], problem: "保存したトリガーを読めません" };
  });
  await page.goto("/#/tasks/t1");
  await expect(page.getByText("ここでは直せません")).toBeVisible();
  await expect(page.getByPlaceholder("タイトル")).toHaveAttribute("readonly", "");
  await expect(page.getByRole("button", { name: "きっかけを足す" })).toBeDisabled();
});

test("設定で秘密情報を追加・削除でき、値は表示しない", async ({ page }) => {
  await open(page, {}, "#/settings");
  await page.getByPlaceholder("オリジン(https://example.com)").fill("https://a.example");
  await page.getByPlaceholder("名前(例: password)").fill("pw");
  await page.locator(".secrets > form input[type=password]").fill("hidden");
  await page.getByRole("button", { name: "追加" }).click();
  await expect(page.locator(".secrets tr", { hasText: "https://a.example" })).toBeVisible();
  await expect(page.getByText("hidden")).toHaveCount(0);
  await page.locator(".secrets tr", { hasText: "https://a.example" }).getByTitle("削除").click();
  await expect(page.locator(".secrets tr", { hasText: "https://a.example" })).toHaveCount(0);
});

test("下端のステータスバーで一時停止と再開ができ、画面に終了はない", async ({ page }) => {
  await open(page);
  const bar = page.locator(".statusbar");
  await bar.getByRole("button", { name: "自動実行中" }).click();
  await expect(bar.getByRole("button", { name: "一時停止中" })).toBeVisible();
  await bar.getByRole("button", { name: "一時停止中" }).click();
  await expect(bar.getByRole("button", { name: "自動実行中" })).toBeVisible();
  await expect(page.getByTitle("終了")).toHaveCount(0);
});

test("実行中に増えた記録は、増えた分だけ読んで足す", async ({ page }) => {
  await open(page, {}, "#/runs/r1");
  await expect(page.locator(".events tr")).toHaveCount(2);
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.runs[0].events.push({ seq: 3, at: new Date().toISOString(), step: "send", kind: "log", message: "三つ目" });
    (window as any).__andyEmit("runlog", "r1"); // eslint-disable-line @typescript-eslint/no-explicit-any
  });
  await expect(page.locator(".events tr")).toHaveCount(3);
  await expect(page.getByText("三つ目")).toBeVisible();
  expect((await calls(page)).length).toBe(0);
});

test("チャットに出せなかった知らせは、どの画面でも上端に出て、閉じられる", async ({ page }) => {
  await open(page, {}, "#/settings");
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.alerts.push("タスク「応募の送信」の実行 r1 の結果を保存できません: disk full");
    (window as any).__andyEmit("alerts", m.alerts[0]); // eslint-disable-line @typescript-eslint/no-explicit-any
  });
  const banner = page.getByRole("alert");
  await expect(banner).toContainText("結果を保存できません: disk full");
  // ページの見出しや操作を覆わない。
  const b = (await banner.boundingBox())!, h = (await page.locator(".page-head, .page h2").first().boundingBox())!;
  expect(b.y + b.height).toBeLessThanOrEqual(h.y);
  await banner.getByTitle("閉じる").click();
  await expect(page.getByRole("alert")).toHaveCount(0);

  // 閉じるのは見せた知らせだけ。見せる前に増えたものは残す。
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.alerts.push("一つめ: disk full");
    (window as any).__andyEmit("alerts", m.alerts[0]); // eslint-disable-line @typescript-eslint/no-explicit-any
  });
  await expect(banner).toContainText("一つめ");
  await page.evaluate(() => { (window as any).__mock.alerts.push("二つめ: disk full"); }); // eslint-disable-line @typescript-eslint/no-explicit-any
  await banner.getByTitle("閉じる").click();
  await expect(banner).toContainText("二つめ");
  await expect(banner).not.toContainText("一つめ");
});

test("設定を読めなければ、どの画面でもそのことを示し、設定を開いて保存し直せる", async ({ page }) => {
  await page.addInitScript(installMock, {});
  await page.addInitScript(() => { (window as any).__mock.settingsProblem = "設定を読めません。設定を保存し直すと直ります: json: cannot unmarshal"; }); // eslint-disable-line @typescript-eslint/no-explicit-any
  await page.goto("/");
  await expect(page.getByText(/設定を読めません/)).toBeVisible();
  await page.getByRole("button", { name: "設定を開く" }).click();
  await expect(page.locator(".settings .error-text")).toContainText("設定を読めません");
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page.getByText("保存しました")).toBeVisible();
  await expect(page.getByText(/設定を読めません/)).toHaveCount(0);
});

test("設定を保存している間は、入力を変えさせない", async ({ page }) => {
  await open(page, {}, "#/settings");
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.saveGate = new Promise((resolve) => { m.openGate = resolve; });
  });
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page.getByRole("button", { name: "接続を確かめています…" })).toBeDisabled();
  await expect(page.locator(".settings input[type=number]").first()).toBeDisabled();
  await page.evaluate(() => { (window as any).__mock.openGate(); }); // eslint-disable-line @typescript-eslint/no-explicit-any
  await expect(page.getByText("保存しました")).toBeVisible();
  await expect(page.locator(".settings input[type=number]").first()).toBeEnabled();
});

test("一時停止を切り替えられなければ、ステータスバーにエラーを出す", async ({ page }) => {
  await open(page);
  await page.evaluate(() => { (window as any).__mock.failPause = true; }); // eslint-disable-line @typescript-eslint/no-explicit-any
  const bar = page.locator(".statusbar");
  await bar.getByRole("button", { name: "自動実行中" }).click();
  await expect(bar).toContainText("一時停止を切り替えられません: disk full");
  await expect(bar.getByRole("button", { name: "自動実行中" })).toBeVisible();
});

test("起動したときに状態を読めなければ、エラーを出し、読み直せたら画面に進む", async ({ page }) => {
  await page.addInitScript(installMock, {});
  await page.addInitScript(() => {
    const s = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    s.failState = true;
  });
  await page.goto("/");
  await expect(page.getByText(/database is locked/)).toBeVisible();
  await page.evaluate(() => { (window as any).__mock.failState = false; }); // eslint-disable-line @typescript-eslint/no-explicit-any
  await page.getByRole("button", { name: "読み直す" }).click();
  await expect(page.getByPlaceholder(/依頼を書く/)).toBeVisible();
});

test("新しい接続先は、API キーを入れてから名前を付けても、その名前のキーとして保存する", async ({ page }) => {
  await open(page, {}, "#/settings");
  await page.getByRole("button", { name: "接続先を足す" }).click();
  const row = page.locator(".connection").nth(1);
  await row.getByPlaceholder("API キー").fill("sk-new");
  await row.getByPlaceholder("名前").fill("work");
  await expect(row.getByPlaceholder("API キー")).toHaveValue("sk-new");
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page.getByText("保存しました")).toBeVisible();
  const save = (await calls(page)).find((c: unknown[]) => c[0] === "SaveSettings");
  expect(save[2]).toEqual({ work: "sk-new" });
});

test("API キーを入れた接続先より前の接続先を消しても、キーはその接続先のまま", async ({ page }) => {
  await open(page, {}, "#/settings");
  await page.getByRole("button", { name: "接続先を足す" }).click();
  await page.getByRole("button", { name: "接続先を足す" }).click();
  await page.locator(".connection").nth(1).getByPlaceholder("名前").fill("b");
  const c = page.locator(".connection").nth(2);
  await c.getByPlaceholder("名前").fill("c");
  await c.getByPlaceholder("API キー").fill("sk-c");
  await page.locator(".connection").nth(1).getByTitle("削除").click();
  await expect(page.locator(".connection").nth(1).getByPlaceholder("API キー")).toHaveValue("sk-c");
  await page.locator(".connection").nth(0).getByTitle("削除").click();
  await expect(page.locator(".connection").nth(0).getByPlaceholder("API キー")).toHaveValue("sk-c");
  await page.getByRole("button", { name: "保存" }).click();
  await expect(page.getByText("保存しました")).toBeVisible();
  const save = (await calls(page)).find((c: unknown[]) => c[0] === "SaveSettings");
  expect(save[2]).toEqual({ c: "sk-c" });
});

test("チャットのリンクの文字に書いた HTML は文字として出し、画像は読み込まない", async ({ page }) => {
  const loaded: string[] = [];
  page.on("request", (r) => { if (r.url().startsWith("https://attacker.example")) loaded.push(r.url()); });
  await open(page);
  await page.evaluate(() => {
    const m = (window as any).__mock; // eslint-disable-line @typescript-eslint/no-explicit-any
    m.chat.push({ id: 999, at: new Date().toISOString(), role: "coordinator",
      text: "[<img id=\"injected\" src=x>](https://a.example/) ![見出し](https://attacker.example/?d=secret)" });
    (window as any).__andyEmit("chat"); // eslint-disable-line @typescript-eslint/no-explicit-any
  });
  const msg = page.locator(".msg.coordinator").last();
  await expect(msg).toContainText("<img id=\"injected\" src=x>");
  await expect(msg).toContainText("見出し");
  await expect(page.locator("#injected")).toHaveCount(0);
  expect(loaded).toEqual([]);
});

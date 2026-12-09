// 画面から本物の Go のバックエンドまで通す結合テスト。LLM はダミーのサーバーで、答えは push で積む。
import type { Page } from "@playwright/test";
import type { TaskSpec } from "../src/api";
import { expect, test, type Reply } from "./fixture";

let calls = 0;
const toolCall = (name: string, args: unknown): Reply => ({ ToolCalls: [{ ID: `call_${++calls}`, Name: name, Args: args }] });
// useTool は、本物の LLM と同じく、ツールの定義を load_tools で読んでから呼ぶ答え。
const useTool = (name: string, args: unknown): Reply[] => [toolCall("load_tools", { names: [name] }), toolCall(name, args)];

const storeTask: TaskSpec = {
  title: "メモを残す", description: "メモをデータストアに書く",
  scenario: { steps: [{ id: "save", op: "store.set", args: { key: "memo/last", value: "ok" } }], output: "\"書きました\"" },
  triggers: [], browserVisible: false,
};

test.describe("初回セットアップ", () => {
  test.use({ setup: true });
  test("接続先を入れるとチャットへ進む", async ({ andy: { page, fake } }) => {
    await page.getByLabel("接続先").selectOption("openai-compatible");
    await page.getByLabel("URL").fill(fake + "/openai/v1");
    await page.getByLabel("モデル").fill("model");
    await page.getByRole("button", { name: "始める" }).click();
    await expect(page.getByPlaceholder(/依頼を書く/)).toBeVisible();
  });
  test("つながらない URL では保存してエラーを示し、このまま進むか直すかを選べる", async ({ andy: { page, fake } }) => {
    await page.getByLabel("接続先").selectOption("openai-compatible");
    await page.getByLabel("URL").fill(fake + "/missing/v1");
    await page.getByLabel("モデル").fill("model");
    await page.getByRole("button", { name: "始める" }).click();
    await expect(page.getByText(/保存しました。接続 openai-compatible につながりません/)).toBeVisible();
    await expect(page.getByRole("button", { name: "始める" })).toBeEnabled();
    await page.getByRole("button", { name: "このまま進む" }).click();
    await expect(page.getByPlaceholder(/依頼を書く/)).toBeVisible();
  });
});

test("チャットの依頼からタスクを登録し、承認して、今すぐ実行できる", async ({ andy: { page, push } }) => {
  await push(...useTool("add_task", storeTask), { Text: "タスクを登録しました。承認してください。" });
  await page.getByPlaceholder(/依頼を書く/).fill("メモを残すタスクを作って");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  await expect(page.getByText("タスクを登録しました。承認してください。")).toBeVisible();

  const card = page.locator(".card.approval").first();
  await expect(card.getByText("メモを残す", { exact: true })).toBeVisible();
  await card.getByRole("button", { name: "承認", exact: true }).click();
  await expect(card.getByText("承認しました")).toBeVisible();

  await card.getByText("メモを残す", { exact: true }).click();
  await page.getByRole("button", { name: "今すぐ実行" }).click();
  await page.getByRole("row", { name: /成功/ }).click();
  await expect(page.locator("pre.output")).toHaveText("\"書きました\"");
});

test("単発実行の承認カードで承認すると実行し、結果がコーディネーターに届く", async ({ andy: { page, push } }) => {
  await push(
    ...useTool("run_scenario", { purpose: "メモを残す", scenario: storeTask.scenario }),
    { Text: "承認を待っています。" },
    { Text: "メモを残しました。" },
  );
  await page.getByPlaceholder(/依頼を書く/).fill("メモを一度だけ残して");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  const card = page.locator(".card.approval").first();
  await expect(card.getByText("目的: メモを残す")).toBeVisible();
  await card.getByRole("button", { name: "一度だけ承認" }).click();
  await expect(card.getByText("承認しました")).toBeVisible();
  await expect(page.getByText("メモを残しました。")).toBeVisible();
});

// approveTask はチャットでタスクを登録させて承認し、タスクの画面を開く。
async function approveTask(page: Page, push: (...r: Reply[]) => Promise<void>, task: TaskSpec) {
  await push(...useTool("add_task", task), { Text: "登録しました。" });
  await page.getByPlaceholder(/依頼を書く/).fill(task.title + "のタスクを作って");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  const card = page.locator(".card.approval").first();
  await card.getByRole("button", { name: "承認", exact: true }).click();
  await expect(card.getByText("承認しました")).toBeVisible();
  await card.getByText(task.title, { exact: true }).click();
}

test("タスクが失敗すると調べた結果を失敗カードに出し、スキップを選べる", async ({ andy: { page, push, answer } }) => {
  const failing = { ...storeTask, title: "在庫を見る", scenario: { steps: [{ id: "check", fail: "\"在庫のページを読めません\"" }] } };
  await answer("investigator", { Text: JSON.stringify({ cause: "在庫のページが変わった", confidence: "中", fix: "セレクタを直す" }) });
  await approveTask(page, push, failing);
  await page.getByRole("button", { name: "今すぐ実行" }).click();
  await page.getByRole("button", { name: "チャット" }).click();
  const card = page.locator(".card.failure").first();
  await expect(card.getByText(/在庫のページを読めません/).first()).toBeVisible();
  await expect(card.getByText("在庫のページが変わった")).toBeVisible();
  await card.getByRole("button", { name: "スキップ" }).click();
  await expect(card.getByText("スキップしました")).toBeVisible();
});

test("秘密情報の入力カードで値を保存すると、設定に名前だけが出る", async ({ andy: { page, push } }) => {
  await push(...useTool("request_secret", { origin: "https://shop.example.com", name: "password", reason: "ログインに使う" }), { Text: "入力をお願いします。" });
  await page.getByPlaceholder(/依頼を書く/).fill("ショップにログインしたい");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  const card = page.locator(".card.secret");
  await card.locator("input[type=password]").fill("s3cret");
  await card.getByRole("button", { name: "保存" }).click();
  await expect(card.getByText("保存しました(値は表示しません)")).toBeVisible();
  await page.getByTitle("設定").click();
  await expect(page.getByText("https://shop.example.com")).toBeVisible();
  await expect(page.getByText("s3cret")).toHaveCount(0);
});

test("ステータスバーで一時停止を切り替えられる", async ({ andy: { page } }) => {
  await page.getByRole("button", { name: "自動実行中" }).click();
  await expect(page.getByRole("button", { name: "一時停止中" })).toBeVisible();
  await page.reload();
  await expect(page.getByRole("button", { name: "一時停止中" })).toBeVisible();
});

test("タスクの画面でタイトルを直して保存すると、読み直しても直したままになる", async ({ andy: { page, push } }) => {
  await approveTask(page, push, storeTask);
  await page.getByRole("textbox", { name: "タイトル" }).fill("メモを残す(毎日)");
  await page.getByRole("button", { name: "保存", exact: true }).click();
  await expect(page.getByRole("button", { name: "保存", exact: true })).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("textbox", { name: "タイトル" })).toHaveValue("メモを残す(毎日)");
});

test("失敗カードで修正を選ぶと、コーディネーターが直し、承認したバージョンで止まったステップから続ける", async ({ andy: { page, push, answer } }) => {
  const failing = { ...storeTask, title: "在庫を見る", scenario: { steps: [{ id: "check", fail: "\"在庫のページを読めません\"" }], output: "\"見ました\"" } };
  await answer("investigator", { Text: JSON.stringify({ cause: "ステップ check が失敗にしている", confidence: "高", fix: "check を store.set にする" }) });
  await approveTask(page, push, failing);
  const id = page.url().split("/tasks/")[1];
  await page.getByRole("button", { name: "今すぐ実行" }).click();
  await page.getByRole("button", { name: "チャット" }).click();
  const card = page.locator(".card.failure").first();
  await expect(card.getByText("ステップ check が失敗にしている")).toBeVisible();

  const fixed = { ...failing, scenario: { steps: [{ id: "check", op: "store.set", args: { key: "stock/last", value: "ok" } }], output: "\"見ました\"" } };
  await push(...useTool("update_task", { id, ...fixed }), { Text: "直しました。" });
  await card.getByRole("button", { name: "修正" }).click();
  await expect(card.getByText(/修正を頼みました/)).toBeVisible();
  // 送るものが変わる直し方なので、承認してから続く。
  const approval = page.locator(".card.approval").last();
  await approval.getByRole("button", { name: "承認", exact: true }).click();
  await expect(approval.getByText("承認しました")).toBeVisible();
  await page.getByRole("row", { name: /成功/ }).click();
  await expect(page.locator("pre.output")).toHaveText("\"見ました\"");
});

test("タスクを削除すると一覧から消える", async ({ andy: { page, push } }) => {
  await approveTask(page, push, storeTask);
  await page.locator("main").getByTitle("削除").first().click(); // 1 つめはタスクの削除(2 つめ以降はステップの削除)
  await page.getByRole("button", { name: "削除", exact: true }).click();
  await expect(page.getByText("メモを残す", { exact: true })).toHaveCount(0);
});

test("AI が頼んだ無効化を承認する前にタスクを消すと、承認カードは取り下げになる", async ({ andy: { page, push } }) => {
  await approveTask(page, push, storeTask);
  const id = new URL(page.url()).hash.split("/").pop();
  await push(...useTool("set_task_enabled", { id, enabled: false }), { Text: "無効にしてよいか確認してください。" });
  await page.getByRole("button", { name: "チャット" }).click();
  await page.getByPlaceholder(/依頼を書く/).fill("メモのタスクを止めて");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  await expect(page.getByText("無効にしてよいか確認してください。")).toBeVisible();

  await page.evaluate((id) => { location.hash = "#/tasks/" + id; }, id);
  await page.locator("main").getByTitle("削除").first().click();
  await page.getByRole("button", { name: "削除", exact: true }).click();
  const card = page.locator(".card.approval").last();
  await card.getByRole("button", { name: "承認", exact: true }).click();
  await expect(card.getByText("取り下げました")).toBeVisible();
});

test("待機中の実行を実行の画面で中止できる", async ({ andy: { page, push } }) => {
  const slow = { ...storeTask, title: "ゆっくり", scenario: { steps: [{ id: "wait", op: "time.sleep", args: { seconds: 60 } }] } };
  await approveTask(page, push, slow);
  await page.getByRole("button", { name: "今すぐ実行" }).click();
  await page.getByRole("row", { name: /待機中/ }).click(); // time.sleep の間は「待機中」
  await page.getByRole("button", { name: "中止" }).click();
  await expect(page.getByRole("heading", { name: /中止/ })).toBeVisible();
});

test("チャットに添付したファイルは、コーディネーターに届き、チャットに残る", async ({ andy: { page, push, requests } }) => {
  await push({ Text: "受け取りました。" });
  await page.locator("input[type=file]").setInputFiles({ name: "memo.txt", mimeType: "text/plain", buffer: Buffer.from("会議は 10 時から") });
  await page.getByPlaceholder(/依頼を書く/).fill("このメモを読んで");
  await page.getByPlaceholder(/依頼を書く/).press("Enter");
  await expect(page.getByText("受け取りました。")).toBeVisible();
  await expect(page.locator(".msg.user .attachment", { hasText: "memo.txt" })).toBeVisible();
  expect(JSON.stringify(await requests())).toContain("memo.txt");
});

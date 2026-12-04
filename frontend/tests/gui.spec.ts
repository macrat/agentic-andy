import { expect, type Page, test } from "@playwright/test";
import { mockApi } from "./mock.ts";

/** エディターの中身を text に置き換える。打鍵ではなく貼り付けで、括弧の自動補完を通さない。 */
async function replaceEditor(page: Page, text: string, editor = ".monaco-editor") {
  await page.evaluate((t) => navigator.clipboard.writeText(t), text);
  await page.locator(editor).first().click();
  await page.keyboard.press("ControlOrMeta+A");
  await page.keyboard.press("ControlOrMeta+V");
}

test("下書きの誤りを位置つきで示し、直したものを承認する", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/scenarios");
  await page.getByRole("link", { name: "invoice-inbox" }).click();
  await expect(page.getByRole("heading", { name: "invoice-inbox" }))
    .toBeVisible();

  await page.getByText("データの流れ").click();
  await expect(page.getByText("引数 keyword、秘密情報 password")).toBeVisible();

  const scenario = { ...state.drafts[0].scenario };
  const broken = { ...scenario, steps: [{ id: "x", op: "unknown" }] };
  await replaceEditor(page, JSON.stringify(broken, null, 2));
  await page.getByRole("button", { name: "下書きとして保存" }).click();
  const problem = page.getByRole("button", { name: /操作 unknown はありません/ });
  await expect(problem).toBeVisible();
  await expect(problem).toContainText("/steps/0/op");
  await expect(page.locator(".editor .squiggly-error")).toBeVisible();
  await expect(page.getByRole("button", { name: "承認する" }))
    .toHaveAttribute("disabled");

  await replaceEditor(page, JSON.stringify(scenario, null, 2));
  await page.getByRole("button", { name: "下書きとして保存" }).click();
  await expect(page.getByText("問題はありません。")).toBeVisible();
  await page.getByRole("button", { name: "承認する" }).click();
  await expect(page).toHaveURL(/#\/scenarios\/invoice-inbox$/);
  await expect(page.getByText("承認済み", { exact: false }).first())
    .toBeVisible();
  expect(state.drafts).toHaveLength(0);
});

test("承認済みのシナリオを引数を渡して動かす", async ({ page }) => {
  await mockApi(page);
  await page.goto("/#/scenarios/daily-report");
  await page.getByText("実行", { exact: true }).last().click();
  await replaceEditor(page, '{"keyword": 1}', ".panel .monaco-editor");
  await page.getByRole("button", { name: "動かす" }).click();
  await expect(page.getByRole("button", { name: /文字列で指定する/ }))
    .toBeVisible();

  await replaceEditor(page, '{"keyword": "請求書"}', ".panel .monaco-editor");
  await page.getByRole("button", { name: "動かす" }).click();
  await expect(page).toHaveURL(/#\/runs\/3f1c2a4e-0000-4000-8000-000000000002$/);
});

test("止まった実行の、エラーの位置をシナリオの中で示す", async ({ page }) => {
  await mockApi(page);
  await page.goto("/#/runs");
  await page.getByRole("link", { name: /daily-report/ }).click();
  await expect(page.getByText("セレクタ #q が見つかりません")).toBeVisible();
  await page.getByRole("link", { name: "止まった位置を見る" }).click();
  await expect(page.locator(".monaco-editor .squiggly-error").first())
    .toBeVisible();
  await expect(page.locator(".monaco-editor .selected-text").first())
    .toBeVisible();
});

test("コーディネーターと 1 本の会話をする", async ({ page }) => {
  await mockApi(page);
  await page.goto("/");
  const chat = page.getByRole("complementary", { name: "コーディネーター" });
  await chat.locator("vscode-textarea textarea").fill("請求書をまとめたい");
  await page.keyboard.press("Enter");
  await expect(chat.locator(".message.user", { hasText: "請求書をまとめたい" }))
    .toBeVisible();
  await expect(chat.locator("strong", { hasText: "請求書をまとめたい" }))
    .toBeVisible();
});

test("設定の誤りを位置つきで示し、秘密情報を登録する", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/settings");
  await replaceEditor(page, '{"models": {"default": 1}}');
  await page.getByRole("button", { name: "保存する" }).click();
  await expect(page.getByRole("button", { name: /モデル名を指定する/ }))
    .toBeVisible();

  const field = (label: string) =>
    page.locator(`vscode-textfield[aria-label="${label}"] input`);
  await field("入力先のオリジン(例: https://example.com)")
    .fill("https://example.com");
  await field("名前").fill("password");
  await field("値").fill("secret");
  await page.getByRole("button", { name: "登録する" }).click();
  await expect(page.getByText("https://example.com の password を登録しました。"))
    .toBeVisible();
  expect(state.secrets).toEqual([
    { origin: "https://example.com", name: "password", value: "secret" },
  ]);
});

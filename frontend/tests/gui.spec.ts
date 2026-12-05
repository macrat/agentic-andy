import { expect, type Page, test } from "@playwright/test";
import { mockApi, revision } from "./mock.ts";

const field = (page: Page, label: string) =>
  page.locator(`vscode-textfield[aria-label="${label}"] input`).first();

async function say(page: Page, text: string) {
  const chat = page.getByRole("region", { name: "コーディネーター" });
  await chat.locator("vscode-textarea textarea").fill(text);
  await page.keyboard.press("Enter");
  return chat;
}

test("初めてなら LLM の接続先を入れてからチャットを開く", async ({ page }) => {
  const state = await mockApi(page, { settings: {} });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "はじめに" })).toBeVisible();
  await field(page, "モデル").fill("claude-sonnet-5-5");
  await field(page, "API キー").fill("sk-test");
  await page.getByRole("button", { name: "保存する" }).click();

  await expect(page.getByRole("region", { name: "コーディネーター" }))
    .toBeVisible();
  expect(state.secrets).toEqual([
    { origin: "https://api.anthropic.com/", name: "api-key", value: "sk-test" },
  ]);
  expect(state.settings).toEqual({
    llm: {
      model: "anthropic/claude-sonnet-5-5",
      providers: {
        anthropic: {
          type: "anthropic",
          baseURL: "https://api.anthropic.com/",
          apiKey: { $secret: "api-key" },
        },
      },
    },
  });
});

test("チャットで頼んだタスクを、その場のカードで承認する", async ({ page }) => {
  const state = await mockApi(page, {
    reply: () => {
      state.tasks["invoice-inbox"] = {
        name: "invoice-inbox",
        approved: false,
        enabled: false,
        pending: true,
        draft: {
          ...state.tasks["daily-report"].current!,
          version: "v9",
          trigger: {
            watch: { folder: "C:\\Invoices", pattern: "*.pdf", param: "keyword" },
          },
          flows: [{ step: "post", path: "/steps/1", to: "browser.click:https://example.com", from: ["watch:C:\\Invoices"], trial: false }],
        },
      };
      return [{ kind: "task", id: "invoice-inbox" }];
    },
  });
  await page.goto("/");
  const chat = await say(page, "請求書をまとめたい");
  await expect(chat.locator(".message.user", { hasText: "請求書をまとめたい" }))
    .toBeVisible();
  const card = chat.getByRole("region", { name: "invoice-inbox の承認" });
  await expect(card.getByText("フォルダ C:\\Invoices に *.pdf が置かれるか変わったとき")).toBeVisible();
  await expect(card.getByText("フォルダ C:\\Invoices に置かれたファイル")).toBeVisible();
  await card.getByRole("button", { name: "承認する" }).click();

  await expect(chat.getByRole("link", { name: "invoice-inbox" })).toBeVisible();
  expect(state.tasks["invoice-inbox"]).toMatchObject({ approved: true, enabled: true });
});

test("頼まれた秘密情報は、会話を通さずキーチェーンへ置く", async ({ page }) => {
  const state = await mockApi(page, {
    reply: () => [{ kind: "secret", origin: "https://example.com", name: "password" }],
  });
  await page.goto("/");
  const chat = await say(page, "ログインして");
  await field(page, "https://example.com の password").fill("hunter2");
  await chat.getByRole("button", { name: "登録する" }).click();
  await expect(chat.getByText("https://example.com の password は登録済みです。"))
    .toBeVisible();
  expect(state.secrets).toEqual([
    { origin: "https://example.com", name: "password", value: "hunter2" },
  ]);
  expect(JSON.stringify(state.chat)).not.toContain("hunter2");
});

test("失敗の報告から、直してもらうかタスクを止める", async ({ page }) => {
  const state = await mockApi(page, {
    reply: (text) => text === "失敗" ? [{ kind: "run", id: "run-1" }] : [],
  });
  await page.goto("/");
  const chat = await say(page, "失敗");
  await expect(chat.getByText("セレクタ #q が見つかりません")).toBeVisible();
  await chat.getByRole("button", { name: "タスクを止める" }).click();
  await expect.poll(() => state.tasks["daily-report"].enabled).toBe(false);

  await chat.getByRole("button", { name: "直してもらう" }).click();
  await expect(chat.locator(".message.user", { hasText: "この失敗を直してください。" }))
    .toBeVisible();
  expect(state.chat.at(-2)?.refs).toEqual([{ kind: "run", id: "run-1" }]);
});

test("タスクの一覧で、いつ動くかと前回の結果を見て、止める", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/tasks");
  const row = page.getByRole("row", { name: /daily-report/ });
  await expect(row.getByText("0 9 * * 1-5")).toBeVisible();
  await expect(row.getByRole("link", { name: /失敗/ })).toBeVisible();
  await row.locator("vscode-checkbox").click();
  await expect.poll(() => state.tasks["daily-report"].enabled).toBe(false);
});

test("タスクを書き出し、読み込んだものは承認するまで動かない", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/tasks/daily-report");
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "書き出す" }).click();
  const file = await download;
  expect(file.suggestedFilename()).toBe("daily-report.json");
  const exported = JSON.parse(
    await new Response(await file.createReadStream() as unknown as ReadableStream).text(),
  );
  const { trigger, scenario } = state.tasks["daily-report"].current!;
  expect(exported).toEqual({ trigger, scenario });

  await page.goto("/#/tasks");
  await page.getByLabel("読み込むタスクのファイル").setInputFiles({
    name: "weekly-report.json",
    mimeType: "application/json",
    buffer: Buffer.from(JSON.stringify(exported)),
  });
  await expect(page).toHaveURL(/#\/tasks\/weekly-report$/);
  await expect(page.getByRole("heading", { name: "承認を待っています" }))
    .toBeVisible();
  expect(state.tasks["weekly-report"]).toMatchObject({ approved: false, enabled: false });
});

test("読み込めないファイルは理由を示す", async ({ page }) => {
  await mockApi(page);
  await page.goto("/#/tasks");
  await page.getByLabel("読み込むタスクのファイル").setInputFiles({
    name: "broken.json",
    mimeType: "application/json",
    buffer: Buffer.from("{"),
  });
  await expect(page.getByText("broken.json は JSON ではありません")).toBeVisible();
});

test("止まった実行の位置を示し、動いたか分からない操作に答えて続ける", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/runs/run-1");
  await expect(page.locator(".banner", { hasText: "セレクタ #q が見つかりません" }))
    .toBeVisible();
  await page.getByRole("button", { name: "止まった位置を見る" }).click();
  await expect(page.locator(".monaco-editor .squiggly-error").first()).toBeVisible();
  await expect(page.locator(".monaco-editor .selected-text").first()).toBeVisible();

  await page.getByRole("button", { name: "動いていた" }).click();
  await expect.poll(() => state.calls).toContain("POST /runs/run-1/resume");
  expect(state.calls).toContain("POST /runs/run-1/effects");
});

test("登録した秘密情報を名前だけ並べ、消せる", async ({ page }) => {
  const state = await mockApi(page);
  state.secrets.push({ origin: "https://example.com", name: "password", value: "x" });
  await page.goto("/#/settings");
  await expect(page.getByRole("cell", { name: "password", exact: true })).toBeVisible();
  await expect(page.getByText("x", { exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "https://example.com の password を消す" })
    .click();
  await expect(page.getByText("まだありません。")).toBeVisible();
});

test("実行が残したアーティファクトを、実行とタスクから開く", async ({ page }) => {
  await mockApi(page);
  const href = `/api/runs/run-1/artifacts/${encodeURIComponent("請求書 1.pdf")}`;
  await page.goto("/#/runs/run-1");
  await expect(page.getByRole("link", { name: "請求書 1.pdf", exact: true }))
    .toHaveAttribute("href", href);
  await expect(page.getByRole("link", { name: "請求書 1.pdf を保存" }))
    .toHaveAttribute("href", `${href}?download=1`);
  await expect(page.getByText("2.0 KB")).toBeVisible();

  await page.goto("/#/tasks/daily-report");
  await expect(page.getByRole("link", { name: "請求書 1.pdf", exact: true }))
    .toBeVisible();
});

test("タスクに渡すファイルを置く", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/tasks/daily-report");
  await page.getByLabel("タスクに渡すファイル").setInputFiles({
    name: "テンプレート.txt",
    mimeType: "text/plain",
    buffer: Buffer.from("こんにちは"),
  });
  await expect(page.getByRole("link", { name: "テンプレート.txt", exact: true }))
    .toBeVisible();
  expect(state.artifacts[0]).toMatchObject({ task: "daily-report", size: 15 });
});

test("残す日数を、既定値から変える", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/settings");
  const days = field(page, "アーティファクトを残す日数");
  await expect(days).toHaveValue("365");
  await expect(field(page, "実行の記録を残す日数")).toHaveValue("30");
  await days.fill("90");
  await page.getByRole("button", { name: "保存する" }).last().click();
  await expect.poll(() => state.settings).toEqual({
    llm: { model: "anthropic/claude-sonnet-5-5" },
    artifacts: { retentionDays: 90 },
  });
});

test("承認の前に、外へ送らずに試しに動かして結果を見る", async ({ page }) => {
  const state = await mockApi(page);
  state.tasks["daily-report"].draft = revision("v2");
  await page.goto("/#/tasks/daily-report");
  const card = page.getByRole("region", { name: "daily-report の承認" });
  await expect(card.getByText("試しに動かすときも押すボタン")).toBeVisible();
  await card.getByRole("button", { name: "試しに動かす" }).click();
  await expect(card.getByRole("link", { name: /試し · 完了/ })).toBeVisible();
  expect(state.calls).toContain("POST /tasks/daily-report/runs");
  expect(state.runs[0]).toMatchObject({ task: "daily-report", trial: true });
  expect(state.tasks["daily-report"].approved).toBe(true);
});

test("すべての自動の起動を一時停止し、状態を下に出す", async ({ page }) => {
  const state = await mockApi(page);
  await page.goto("/#/tasks");
  await page.getByText("すべて一時停止").click();
  await expect.poll(() => state.paused).toBe(true);
  await expect(page.getByRole("link", { name: "自動の起動を一時停止中" })).toBeVisible();
});

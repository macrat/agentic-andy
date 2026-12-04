import { type BrowserContext, chromium, type Page } from "playwright";
import { z } from "zod";
import { Expr, Secret } from "../expr.ts";
import { inside } from "../paths.ts";
import type { Op, SecretInput, Workdir } from "./op.ts";

type Browser = Workdir & { browser: BrowserSession };

/** ブラウザで開けるのは Scenario.origins の中だけ。 */
export const browserOps = {
  "browser.open": {
    args: { url: Expr },
    output: "null",
    destination: ({ url }) =>
      typeof url === "string" ? `browser.open:${url}` : undefined,
    async run({ url }, { browser }) {
      const page = await browser.page();
      await page.goto(new URL(String(url), page.url()).href);
      await browser.save();
      return null;
    },
  },
  /**
   * 入力からクリックまでを 1 つの操作にして、途中で止まっても再開時に入力からやり直す。
   * 秘密情報は、入力するページの実際のオリジンで保管庫から引く。
   */
  "browser.click": {
    args: {
      selector: Expr,
      fill: z.record(z.string(), z.union([Secret, Expr])).optional().describe(
        "クリックの前に入力する、セレクタと値の組。入力と送信を 1 つの操作として記録する",
      ),
    },
    output: "null",
    effect: true,
    async run({ selector, fill = {} }, { browser }) {
      const page = await browser.page();
      for (const [field, value] of Object.entries(fill as object)) {
        const text = typeof value === "function"
          ? await (value as SecretInput)(new URL(page.url()).origin)
          : String(value);
        await page.locator(field).fill(text);
      }
      await page.locator(String(selector)).click();
      await page.waitForLoadState();
      await browser.save();
      return null;
    },
  },
  "browser.read": {
    args: {
      selector: Expr,
      attribute: z.string().optional().describe("省くとテキストを読む"),
      all: z.boolean().optional(),
    },
    output:
      "all が true なら一致したすべての値の配列、そうでなければ最初の値(なければ null)",
    async run({ selector, attribute, all }, { browser }) {
      const page = await browser.page();
      const values = await page.locator(String(selector)).evaluateAll(
        (elements, name) =>
          elements.map((e) =>
            name === null
              ? (e as unknown as { innerText: string }).innerText
              : e.getAttribute(name)
          ),
        attribute === undefined ? null : String(attribute),
      );
      return all ? values : values[0] ?? null;
    },
  },
  "browser.download": {
    args: {
      selector: Expr.describe("クリックするとダウンロードが始まる要素"),
      path: Expr,
    },
    output: "保存したパス",
    async run({ selector, path }, { browser, workdir }) {
      const page = await browser.page();
      const [download] = await Promise.all([
        page.waitForEvent("download"),
        page.locator(String(selector)).click(),
      ]);
      await download.saveAs(await inside(workdir, String(path)));
      return path;
    },
  },
} satisfies Record<string, Op<Browser>>;

/**
 * 1 回の実行が使うブラウザ。ページの表示状態そのものは保存できないので、
 * 開いている URL と Cookie・ストレージをファイルに保存し、再開時はそこから開き直す。
 * ページを移れるのは origins の中だけで、外へのページ遷移は送る前に止める。
 */
export type BrowserSession = {
  /** ページを返す。最初に呼んだときにブラウザを起動し、保存したところから開き直す。 */
  page(): Promise<Page>;
  save(): Promise<void>;
  close(): Promise<void>;
};

type Saved = {
  url: string;
  storage: Awaited<ReturnType<BrowserContext["storageState"]>>;
};

/** 単一の実行ファイルでも動くように、Playwright が落とす Chromium ではなく OS に入っているブラウザを使う。 */
const channel = Deno.build.os === "windows" ? "msedge" : "chrome";

export function browserSession(
  path: string,
  origins: string[],
): BrowserSession {
  const allowed = new Set(origins.map((o) => new URL(o).origin));
  let opened: Promise<Page> | undefined;
  const open = async () => {
    const [saved, browser] = await Promise.all([
      Deno.readTextFile(path).then(JSON.parse, () => undefined) as Promise<
        Saved | undefined
      >,
      chromium.launch({ channel }),
    ]);
    const page = await browser.newPage({ storageState: saved?.storage });
    await page.route("**", (route, request) =>
      request.isNavigationRequest() &&
        !allowed.has(new URL(request.url()).origin)
        ? route.abort("blockedbyclient")
        : route.continue());
    if (saved) await page.goto(saved.url);
    return page;
  };
  const session: BrowserSession = {
    page: () => opened ??= open(),
    async save() {
      const page = await session.page();
      const storage = await page.context().storageState();
      const saved: Saved = { url: page.url(), storage };
      await Deno.writeTextFile(path, JSON.stringify(saved));
    },
    async close() {
      if (opened) await (await opened).context().browser()?.close();
    },
  };
  return session;
}

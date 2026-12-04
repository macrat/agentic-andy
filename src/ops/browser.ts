import {
  type Browser,
  type BrowserContext,
  chromium,
  type Page,
} from "playwright";
import { inside } from "./file.ts";
import type { Op, OpContext } from "./op.ts";

export const browserOps: Record<string, Op> = {
  "browser.open": async ({ url }, { browser }) => {
    const page = await browser.page();
    await page.goto(new URL(String(url), page.url()).href);
    await browser.save();
  },
  /**
   * 入力からクリックまでを 1 つの操作にして、途中で止まっても再開時に入力からやり直す。
   * 入力値は秘密情報のことがあるので、記録に残るエラーメッセージから伏せる。
   */
  "browser.click": async ({ selector, fill = {} }, { browser }) => {
    const page = await browser.resume();
    for (const [field, value] of Object.entries(fill as object)) {
      const text = String(value);
      await page.locator(field).fill(text).catch((error) => {
        throw new Error(String(error.message).replaceAll(text, "***"));
      });
    }
    await page.locator(String(selector)).click();
    await page.waitForLoadState();
    await browser.save();
  },
  "browser.read": async ({ selector, attribute, all }, { browser }) => {
    const found = (await browser.resume()).locator(String(selector));
    if (attribute === undefined) {
      return all ? await found.allInnerTexts() : await found.innerText();
    }
    const name = String(attribute);
    return all
      ? await found.evaluateAll(
        (elements, name) => elements.map((e) => e.getAttribute(name)),
        name,
      )
      : await found.getAttribute(name);
  },
  "browser.download": async ({ selector, path }, context: OpContext) => {
    const page = await context.browser.resume();
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      page.locator(String(selector)).click(),
    ]);
    await download.saveAs(await inside(context.workdir, String(path)));
    return path;
  },
};

/**
 * 1 回の実行が使うブラウザ。ページの表示状態そのものは保存できないので、
 * 開いている URL と Cookie・ストレージをファイルに保存し、再開時はそこから開き直す。
 */
export type BrowserSession = {
  /** ページを返す。最初に呼んだときにブラウザを起動し、保存した Cookie などを読み込む。 */
  page(): Promise<Page>;
  /** ページを返す。再開直後でまだ何も開いていなければ、保存した URL を開き直す。 */
  resume(): Promise<Page>;
  save(): Promise<void>;
  close(): Promise<void>;
};

type Saved = {
  url: string;
  storage: Awaited<ReturnType<BrowserContext["storageState"]>>;
};

export function browserSession(path: string): BrowserSession {
  let opened: Promise<{ browser: Browser; page: Page; saved?: Saved }>;
  const open = async () => {
    const saved: Saved | undefined = await Deno.readTextFile(path).then(
      JSON.parse,
      () => undefined,
    );
    const browser = await chromium.launch();
    const page = await browser.newPage({ storageState: saved?.storage });
    return { browser, page, saved };
  };
  const session: BrowserSession = {
    page: async () => (await (opened ??= open())).page,
    async resume() {
      const { page, saved } = await (opened ??= open());
      if (page.url() === "about:blank" && saved) await page.goto(saved.url);
      return page;
    },
    async save() {
      const page = await session.page();
      const storage = await page.context().storageState();
      const saved: Saved = { url: page.url(), storage };
      await Deno.writeTextFile(path, JSON.stringify(saved));
    },
    async close() {
      if (opened) await (await opened).browser.close();
    },
  };
  return session;
}

// テストごとに、空のデータフォルダで cmd/e2e のサーバーを起動し、そのページを開く。
import { test as base, type Page } from "@playwright/test";
import { spawn, type ChildProcess } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { binary } from "./build";

// Reply は LLM のダミーが返す 1 回分の答え(Go の fakeai.Reply)。
export type Reply = { Text?: string; ToolCalls?: { ID: string; Name: string; Args: unknown }[]; Status?: number };

export type Andy = {
  page: Page;
  // fake は LLM と Jev のダミーのサーバーの URL(OpenAI 互換は fake + "/openai/v1")。
  fake: string;
  // push は LLM のダミーに、次に返す答えを積む。
  push: (...replies: Reply[]) => Promise<void>;
  // answer は、モデル model(調査セッションは "investigator")への答えを決める。積んだ答えより優先する。
  answer: (model: string, reply: Reply) => Promise<void>;
};

const freePort = () => new Promise<number>((resolve, reject) => {
  const s = createServer().listen(0, "127.0.0.1", () => {
    const port = (s.address() as { port: number }).port;
    s.close(() => resolve(port));
  }).on("error", reject);
});

async function start(setup: boolean): Promise<{ proc: ChildProcess; url: string; fake: string; dir: string }> {
  const dir = mkdtempSync(join(tmpdir(), "andy-e2e-"));
  const port = await freePort();
  const proc = spawn(binary, ["-data", join(dir, "data"), ...(setup ? ["-setup"] : [])], {
    env: { ...process.env, WAILS_SERVER_PORT: String(port), WAILS_SERVER_HOST: "127.0.0.1" },
    stdio: ["ignore", "pipe", "inherit"],
  });
  const fake = await new Promise<string>((resolve, reject) => {
    createInterface({ input: proc.stdout! }).once("line", resolve);
    proc.once("exit", (code) => reject(new Error(`e2e のサーバーが終わりました: ${code}`)));
  });
  const url = `http://127.0.0.1:${port}/`;
  for (let i = 0; ; i++) {
    try {
      if ((await fetch(url)).ok) break;
    } catch (e) {
      if (i > 100) throw e;
    }
    await new Promise((r) => setTimeout(r, 100));
  }
  return { proc, url, fake, dir };
}

async function control(url: string, body: unknown) {
  const res = await fetch(url, { method: "POST", body: JSON.stringify(body) });
  if (!res.ok) throw new Error(await res.text());
}

export const test = base.extend<{ setup: boolean; andy: Andy }>({
  setup: [false, { option: true }],
  andy: async ({ page, setup }, use) => {
    const s = await start(setup);
    await page.goto(s.url);
    await use({
      page,
      fake: s.fake,
      push: (...replies) => control(s.fake + "/control/push", replies),
      answer: (model, reply) => control(s.fake + "/control/answer/" + model, reply),
    });
    s.proc.kill();
    await new Promise((r) => s.proc.once("exit", r));
    rmSync(s.dir, { recursive: true, force: true });
  },
});

export { expect } from "@playwright/test";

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
  // requests は LLM のダミーが受け取った要求(OpenAI 互換の本文)。
  requests: () => Promise<unknown[]>;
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
  const exited = new Promise<never>((_, reject) => proc.once("exit", (code) => reject(new Error(`e2e のサーバーが終わりました: ${code}`))));
  exited.catch(() => {}); // 待っていないときに終わっても、ここでは扱わない(stop で扱う)
  const url = `http://127.0.0.1:${port}/`;
  try {
    const fake = await Promise.race([
      new Promise<string>((resolve) => createInterface({ input: proc.stdout! }).once("line", resolve)),
      exited,
    ]);
    await Promise.race([ready(url), exited]);
    return { proc, url, fake, dir };
  } catch (e) {
    await stop(proc, dir);
    throw e;
  }
}

// ready は url が 200 を返すまで待つ(10 秒まで)。
async function ready(url: string) {
  let last: unknown;
  for (let i = 0; i < 100; i++) {
    try {
      const res = await fetch(url);
      if (res.ok) return;
      last = new Error(`${url} が ${res.status} を返しました`);
    } catch (e) {
      last = e;
    }
    await new Promise((r) => setTimeout(r, 100));
  }
  throw last;
}

// stop はサーバーを止め、データフォルダを消す。もう終わっていれば待たない。
async function stop(proc: ChildProcess, dir: string) {
  if (proc.exitCode === null && proc.signalCode === null) {
    const exit = new Promise((r) => proc.once("exit", r));
    proc.kill();
    await exit;
  }
  rmSync(dir, { recursive: true, force: true });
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
      requests: async () => (await fetch(s.fake + "/control/requests")).json(),
    });
    await stop(s.proc, s.dir);
  },
});

export { expect } from "@playwright/test";

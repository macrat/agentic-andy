import { join } from "@std/path";
import { z } from "zod";
import { parse } from "./check.ts";
import { flows } from "./flows.ts";
import { browserSession } from "./ops/browser.ts";
import { mcpServersFromFile, mcpSession } from "./ops/mcp.ts";
import { ops } from "./ops/mod.ts";
import { envModels } from "./ops/models.ts";
import { pathSegment } from "./paths.ts";
import { digest, run } from "./runner.ts";
import { type Execute, runs } from "./runs.ts";
import { Scenario } from "./scenario.ts";
import { keyring, saveSecret, type Secrets } from "./secrets.ts";

/** 利用者に返す誤り。直し方が分かるように場所付きの文で書く。 */
export type Rejected = { errors: string[] };

export type Andy = Awaited<ReturnType<typeof andy>>;

/**
 * 常駐して、シナリオの下書き・承認・起動と、実行の再開・記録を受け持つ。
 * 置き場は dir の下に、下書き `drafts/`、承認済み `scenarios/`、実行の記録 `runs/`、
 * シナリオごとの作業フォルダ `work/`、ブラウザのセッション `browser/`、MCP サーバーの設定 `mcp.json`。
 * 作ると、終わっていない実行を続きから動かし、承認済みのシナリオの定期起動を設定する。
 */
export async function andy(
  dir: string,
  vault: { secrets: Secrets; save: typeof saveSecret } = {
    secrets: keyring,
    save: saveSecret,
  },
) {
  const { secrets } = vault;
  const drafts = join(dir, "drafts");
  const approved = join(dir, "scenarios");
  await Deno.mkdir(drafts, { recursive: true });
  await Deno.mkdir(approved, { recursive: true });
  const path = (folder: string, name: string) =>
    join(folder, `${pathSegment(name)}.json`);
  const read = async (name: string) =>
    Scenario.parse(JSON.parse(await Deno.readTextFile(path(approved, name))));

  const execute: Execute = async ({ scenario, params }, journal, id) => {
    const workdir = join(dir, "work", pathSegment(scenario.name));
    await Deno.mkdir(workdir, { recursive: true });
    await Deno.mkdir(join(dir, "browser"), { recursive: true });
    const mcp = mcpSession(
      await mcpServersFromFile(join(dir, "mcp.json")),
      secrets,
    );
    const browser = browserSession(
      path(join(dir, "browser"), id),
      scenario.origins ?? [],
    );
    try {
      return await run(scenario, {
        ops,
        journal,
        secrets,
        context: { workdir, browser, mcp, models: envModels() },
      }, params);
    } finally {
      await Promise.all([mcp.close(), browser.close()]);
    }
  };
  const store = runs(join(dir, "runs"), execute);

  /** 終わるのを待たずに戻る。失敗した実行は、次に作ったときに続きから動かす。 */
  const background = (id: string, running: Promise<void>) => {
    running.then(
      () => console.log(`${id}: 終了`),
      (error) => console.error(`${id}: 失敗`, error),
    );
    return id;
  };
  const start = (scenario: Scenario, params: Record<string, unknown> = {}) => {
    const id = crypto.randomUUID();
    return background(id, store.start(id, scenario, params));
  };

  const schedules = new Map<string, AbortController>();
  const schedule = (scenario: Scenario) => {
    schedules.get(scenario.name)?.abort();
    schedules.delete(scenario.name);
    if (!scenario.schedule) return;
    const controller = new AbortController();
    schedules.set(scenario.name, controller);
    Deno.cron(
      scenario.name,
      scenario.schedule,
      { signal: controller.signal },
      () => void start(scenario),
    );
  };

  for (const id of await store.unfinished()) background(id, store.resume(id));
  const names = async () =>
    (await Array.fromAsync(Deno.readDir(approved)))
      .map((e) => e.name.replace(/\.json$/, ""))
      .sort();
  for (const name of await names()) schedule(await read(name));

  return {
    /** シナリオを書くための JSON Schema。 */
    schema: () => z.toJSONSchema(Scenario),

    /**
     * 下書きを検証して置く。通れば、承認画面に出すデータの流れと、承認に要る版を返す。
     * 同じ名前の下書きは置き換える。
     */
    async draft(json: unknown) {
      const parsed = parse(json);
      if ("errors" in parsed) return parsed;
      const { scenario } = parsed;
      const text = JSON.stringify(scenario);
      await Deno.writeTextFile(path(drafts, scenario.name), text);
      return {
        name: scenario.name,
        version: await digest(text),
        flows: flows(scenario),
      };
    },

    /** 承認画面で見せた版の下書きだけを登録し、定期起動を設定し直す。 */
    async approve(name: string, version: string): Promise<Rejected | null> {
      const text = await Deno.readTextFile(path(drafts, name));
      if (await digest(text) !== version) {
        return { errors: ["下書きが承認画面で見たものから変わっています"] };
      }
      await Deno.rename(path(drafts, name), path(approved, name));
      schedule(Scenario.parse(JSON.parse(text)));
      return null;
    },

    /** 承認済みのシナリオ。 */
    async scenarios() {
      return await Promise.all((await names()).map(read));
    },

    async scenario(name: string) {
      const scenario = await read(name);
      return { scenario, flows: flows(scenario) };
    },

    /** 承認済みのシナリオを引数を渡して動かし始め、実行 ID を返す。 */
    async start(name: string, params: Record<string, unknown>) {
      const scenario = await read(name);
      const want = Object.keys(scenario.params ?? {}).sort().join();
      const got = Object.keys(params).sort().join();
      if (want !== got) {
        return { errors: [`引数は ${want || "なし"} です`] } satisfies Rejected;
      }
      return { id: start(scenario, params) };
    },

    /** 秘密情報を、入力先のオリジンと名前で保管庫に置く。 */
    saveSecret: vault.save,

    runs: store.list,
    run: store.info,
    settled: store.settled,
  };
}

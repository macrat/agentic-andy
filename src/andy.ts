import { join } from "@std/path";
import { z } from "zod";
import { checkParams, parse } from "./check.ts";
import { flows } from "./flows.ts";
import { browserSession } from "./ops/browser.ts";
import { mcpServersFromFile, mcpSession } from "./ops/mcp.ts";
import { ops } from "./ops/mod.ts";
import { envModels } from "./ops/models.ts";
import { jsonNames, pathSegment } from "./paths.ts";
import { digest, run } from "./runner.ts";
import { runs } from "./runs.ts";
import { Scenario } from "./scenario.ts";
import { keyring, saveSecret, type Secrets } from "./secrets.ts";

/** 利用者の要求の誤り。直し方が分かる文で書く。missing は指したものがないこと。 */
export class Rejected extends Error {
  constructor(readonly errors: string[], readonly missing = false) {
    super(errors.join("\n"));
  }
}

export type Andy = Awaited<ReturnType<typeof andy>>;

/**
 * 常駐して、シナリオの下書き・承認・起動と、実行の再開・記録を受け持つ。
 * 置き場は dir の下に、下書き `drafts/`、承認済み `scenarios/`、実行の記録 `runs/`、
 * シナリオごとの作業フォルダ `work/`、ブラウザのセッション `browser/`、MCP サーバーの設定 `mcp.json`。
 * 作ると、終わっていない実行を続きから動かし、承認済みのシナリオの定期起動を設定する。
 */
export async function andy(
  dir: string,
  secrets: Secrets = keyring,
  save: typeof saveSecret = saveSecret,
) {
  const folders = ["drafts", "scenarios", "work", "browser"].map((d) =>
    join(dir, d)
  );
  await Promise.all(folders.map((d) => Deno.mkdir(d, { recursive: true })));
  const [drafts, approved, work, browsers] = folders;
  const path = (folder: string, name: string) =>
    join(folder, `${pathSegment(name)}.json`);
  /** 名前の誤りも、ないことと同じに扱う。 */
  const load = async (folder: string, name: string) => {
    try {
      Scenario.shape.name.parse(name);
      return await Deno.readTextFile(path(folder, name));
    } catch (error) {
      if (
        error instanceof Deno.errors.NotFound || error instanceof z.ZodError
      ) throw new Rejected([`シナリオ ${name} がありません`], true);
      throw error;
    }
  };
  const read = async (name: string) =>
    Scenario.parse(JSON.parse(await load(approved, name)));

  const models = envModels();
  const store = await runs(
    join(dir, "runs"),
    async ({ scenario, params }, journal, id) => {
      const workdir = join(work, pathSegment(scenario.name));
      await Deno.mkdir(workdir, { recursive: true });
      const mcp = mcpSession(
        await mcpServersFromFile(join(dir, "mcp.json")),
        secrets,
      );
      const browser = browserSession(
        path(browsers, id),
        scenario.origins ?? [],
      );
      try {
        return await run(scenario, {
          ops,
          journal,
          secrets,
          context: { workdir, browser, mcp, models },
        }, params);
      } finally {
        await Promise.all([mcp.close(), browser.close()]);
      }
    },
  );

  /** 終わるのを待たずに戻る。失敗した実行は、次に作ったときに続きから動かす。 */
  const background = (id: string, running: Promise<void>) =>
    running.then(
      () => console.log(`${id}: 終了`),
      (error) => console.error(`${id}: 失敗`, error),
    );
  const launch = (scenario: Scenario, params: Record<string, unknown> = {}) => {
    const id = crypto.randomUUID();
    background(id, store.start(id, scenario, params));
    return id;
  };

  const schedules = new Map<string, AbortController>();
  const schedule = (scenario: Scenario) => {
    schedules.get(scenario.name)?.abort();
    if (!scenario.schedule) return;
    const controller = new AbortController();
    schedules.set(scenario.name, controller);
    Deno.cron(
      scenario.name,
      scenario.schedule,
      { signal: controller.signal },
      () => void launch(scenario),
    );
  };

  for (const id of await store.unfinished()) background(id, store.resume(id));
  /** 承認済みのシナリオ。 */
  const scenarios = async () =>
    await Promise.all((await jsonNames(approved)).map(read));
  (await scenarios()).forEach(schedule);

  return {
    /** シナリオを書くための JSON Schema。 */
    schema: () => z.toJSONSchema(Scenario),

    /**
     * 下書きを検証して置く。通れば、承認画面に出すデータの流れと、承認に要る版を返す。
     * 同じ名前の下書きは置き換える。
     */
    async draft(json: unknown) {
      const parsed = parse(json);
      if ("errors" in parsed) throw new Rejected(parsed.errors);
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
    async approve(name: string, version: string) {
      const text = await load(drafts, name);
      if (await digest(text) !== version) {
        throw new Rejected(["下書きが承認画面で見たものから変わっています"]);
      }
      await Deno.rename(path(drafts, name), path(approved, name));
      schedule(Scenario.parse(JSON.parse(text)));
    },

    scenarios,

    async scenario(name: string) {
      const scenario = await read(name);
      return { scenario, flows: flows(scenario) };
    },

    /** 承認済みのシナリオを引数を渡して動かし始め、実行 ID を返す。 */
    async start(name: string, params: Record<string, unknown>) {
      const scenario = await read(name);
      const errors = checkParams(scenario, params);
      if (errors.length) throw new Rejected(errors);
      return { id: launch(scenario, params) };
    },

    /** 秘密情報を、入力先のオリジンと名前で保管庫に置く。 */
    saveSecret: save,

    runs: store.list,

    async run(id: string) {
      try {
        z.uuid().parse(id);
        return await store.info(id);
      } catch (error) {
        if (
          error instanceof Deno.errors.NotFound || error instanceof z.ZodError
        ) throw new Rejected([`実行 ${id} がありません`], true);
        throw error;
      }
    },

    settled: store.settled,
  };
}

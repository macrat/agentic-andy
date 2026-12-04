import { basename, join } from "@std/path";
import { z } from "zod";
import { type Journal, openJournal, readJournal } from "./journal.ts";
import { pathSegment } from "./paths.ts";
import { Scenario } from "./scenario.ts";

const Copy = z.object({
  scenario: Scenario,
  params: z.record(z.string(), z.unknown()),
  output: z.unknown().optional(),
});
type Copy = z.infer<typeof Copy>;

export type Execute = (
  copy: Copy,
  journal: Journal,
  id: string,
) => Promise<unknown>;

/**
 * 実行ごとに、記録 `<id>.jsonl` と、始めたときのシナリオと引数の写し `<id>.json` を置く。
 * 終わっていない実行の写しは `active/` にあり、シナリオが書き換わっていても写しのまま続きを動かす。
 * 終わった実行の写しには、シナリオの output の値も入れる。
 * 失敗した実行は、次に動かすまでエラーを `<id>.error` に残す。
 */
export function runs(dir: string, execute: Execute) {
  const active = join(dir, "active");
  const file = (id: string, extension: string) =>
    join(dir, pathSegment(id) + extension);
  const copy = (id: string) => join(active, `${pathSegment(id)}.json`);
  const running = new Map<string, Promise<void>>();

  const go = async (id: string) => {
    const saved = Copy.parse(JSON.parse(await Deno.readTextFile(copy(id))));
    await Deno.remove(file(id, ".error")).catch(ignoreNotFound);
    let output;
    try {
      output = await execute(saved, await openJournal(file(id, ".jsonl")), id);
    } catch (error) {
      await Deno.writeTextFile(file(id, ".error"), (error as Error).message);
      throw error;
    }
    const done = JSON.stringify({ ...saved, output } satisfies Copy);
    await Deno.writeTextFile(file(id, ".json"), done);
    await Deno.remove(copy(id));
  };

  /** 同じ実行を同時には動かさない。動いている間は running に置く。 */
  const track = (id: string, act: () => Promise<void>) => {
    if (running.has(id)) throw new Error(`実行中です: ${id}`);
    const done = act().finally(() => running.delete(id));
    running.set(id, done);
    return done;
  };

  /** 実行の写し・状態・エラー・記録。 */
  const info = async (id: string) => {
    const unfinished = await Deno.readTextFile(copy(id)).catch(ignoreNotFound);
    const saved = Copy.parse(
      JSON.parse(unfinished ?? await Deno.readTextFile(file(id, ".json"))),
    );
    const state = running.has(id)
      ? "running"
      : unfinished === undefined
      ? "done"
      : "stopped";
    const error = await Deno.readTextFile(file(id, ".error")).catch(
      ignoreNotFound,
    );
    const journal = await readJournal(file(id, ".jsonl"));
    return { ...saved, state, error, journal: Object.fromEntries(journal) };
  };

  const ids = async (folder: string) => {
    await Deno.mkdir(folder, { recursive: true });
    return (await Array.fromAsync(Deno.readDir(folder)))
      .filter((e) => e.isFile && e.name.endsWith(".json"))
      .map((e) => basename(e.name, ".json"));
  };

  return {
    /** 終わっていない実行を写しから続ける。 */
    resume: (id: string) => track(id, () => go(id)),
    info,
    unfinished: () => ids(active),
    /** すべての実行の状態。 */
    async list() {
      const all = [...await ids(active), ...await ids(dir)];
      return await Promise.all(all.map(async (id) => {
        const { scenario, state, error } = await info(id);
        return { id, scenario: scenario.name, state, error };
      }));
    },
    /** 動いている実行が終わるのを待つ。失敗しても待つだけで投げない。 */
    async settled(id: string) {
      await running.get(id)?.catch(() => {});
    },
    start: (id: string, scenario: Scenario, params: Copy["params"]) =>
      track(id, async () => {
        await Deno.mkdir(active, { recursive: true });
        await Deno.writeTextFile(
          copy(id),
          JSON.stringify({ scenario, params } satisfies Copy),
        );
        await go(id);
      }),
  };
}

function ignoreNotFound(error: unknown): undefined {
  if (!(error instanceof Deno.errors.NotFound)) throw error;
}

import { join } from "@std/path";
import { z } from "zod";
import { type Journal, openJournal, readJournal } from "./journal.ts";
import { jsonNames, pathSegment } from "./paths.ts";
import { Scenario } from "./scenario.ts";

const Copy = z.object({
  scenario: Scenario,
  params: z.record(z.string(), z.unknown()),
  output: z.unknown().optional(),
  error: z.string().optional(),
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
 * 写しには、終わればシナリオの output の値を、失敗すれば次に動かすまでエラーを入れる。
 */
export async function runs(dir: string, execute: Execute) {
  const active = join(dir, "active");
  await Deno.mkdir(active, { recursive: true });
  const path = (folder: string, id: string, extension = ".json") =>
    join(folder, pathSegment(id) + extension);
  const write = (folder: string, id: string, copy: Copy) =>
    Deno.writeTextFile(path(folder, id), JSON.stringify(copy));
  const running = new Map<string, Promise<void>>();

  const go = async (id: string) => {
    const { error: _, ...saved } = Copy.parse(
      JSON.parse(await Deno.readTextFile(path(active, id))),
    );
    let output;
    try {
      output = await execute(
        saved,
        await openJournal(path(dir, id, ".jsonl")),
        id,
      );
    } catch (error) {
      await write(active, id, { ...saved, error: (error as Error).message });
      throw error;
    }
    await write(dir, id, { ...saved, output });
    await Deno.remove(path(active, id));
  };

  /** 同じ実行を同時には動かさない。動いている間は running に置く。 */
  const track = (id: string, act: () => Promise<void>) => {
    if (running.has(id)) throw new Error(`実行中です: ${id}`);
    const done = act().finally(() => running.delete(id));
    running.set(id, done);
    return done;
  };

  /** 実行の写しと状態。写しがなければ NotFound を投げる。 */
  const read = async (id: string) => {
    try {
      const copy = await Deno.readTextFile(path(active, id));
      return { copy, state: running.has(id) ? "running" : "stopped" };
    } catch (error) {
      if (!(error instanceof Deno.errors.NotFound)) throw error;
      return { copy: await Deno.readTextFile(path(dir, id)), state: "done" };
    }
  };

  return {
    /** 終わっていない実行を写しから続ける。 */
    resume: (id: string) => track(id, () => go(id)),
    start: (id: string, scenario: Scenario, params: Copy["params"]) =>
      track(id, async () => {
        await write(active, id, { scenario, params });
        await go(id);
      }),
    unfinished: () => jsonNames(active),
    /** 実行の写し・状態・記録。 */
    async info(id: string) {
      const [{ copy, state }, journal] = await Promise.all([
        read(id),
        readJournal(path(dir, id, ".jsonl")),
      ]);
      return {
        ...Copy.parse(JSON.parse(copy)),
        state,
        journal: Object.fromEntries(journal),
      };
    },
    /** すべての実行の、シナリオの名前・状態・エラー。 */
    async list() {
      const ids = (await Promise.all([jsonNames(active), jsonNames(dir)]))
        .flat();
      return await Promise.all(ids.map(async (id) => {
        const { copy, state } = await read(id);
        const { scenario, error } = JSON.parse(copy);
        return { id, scenario: scenario.name as string, state, error };
      }));
    },
    /** 動いている実行が終わるのを待つ。失敗しても待つだけで投げない。 */
    async settled(id: string) {
      await running.get(id)?.catch(() => {});
    },
  };
}

import { basename, join } from "@std/path";
import { type Journal, openJournal } from "./journal.ts";
import { pathSegment } from "./path_segment.ts";
import { Scenario } from "./scenario.ts";

/**
 * 実行ごとに、記録 `<id>.jsonl` と始めたときのシナリオの写し `<id>.json` を置く。
 * 終わっていない実行の写しは `active/` にあり、シナリオが書き換わっていても写しのまま続きを動かす。
 */
export function runs(
  dir: string,
  execute: (scenario: Scenario, journal: Journal, id: string) => Promise<void>,
) {
  const active = join(dir, "active");
  const copy = (id: string) => `${pathSegment(id)}.json`;
  const resume = async (id: string) => {
    const scenario = Scenario.parse(
      JSON.parse(await Deno.readTextFile(join(active, copy(id)))),
    );
    await execute(scenario, await openJournal(join(dir, `${id}.jsonl`)), id);
    await Deno.rename(join(active, copy(id)), join(dir, copy(id)));
  };
  return {
    resume,
    async start(id: string, scenario: Scenario) {
      await Deno.mkdir(active, { recursive: true });
      await Deno.writeTextFile(
        join(active, copy(id)),
        JSON.stringify(scenario),
      );
      await resume(id);
    },
    async *unfinished(): AsyncGenerator<string> {
      await Deno.mkdir(active, { recursive: true });
      for await (const { name } of Deno.readDir(active)) {
        yield basename(name, ".json");
      }
    },
  };
}

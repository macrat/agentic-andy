import { join } from "@std/path";
import { type Journal, openJournal } from "./journal.ts";
import { pathSegment } from "./path_segment.ts";
import type { Scenario } from "./scenario.ts";

/**
 * 実行ごとの記録をフォルダに 1 ファイルずつ置く。始めたシナリオの写しも記録に持ち、
 * 待機中や途中で止まった実行は、シナリオが書き換わっていても写しのまま続きを動かす。
 */
export function runs(
  dir: string,
  execute: (scenario: Scenario, journal: Journal) => Promise<void>,
) {
  const path = (id: string) => join(dir, `${pathSegment(id)}.jsonl`);
  return {
    async start(id: string, scenario: Scenario) {
      const journal = await openJournal(path(id));
      const copy = await journal.get("$scenario");
      if (!copy) await journal.put("$scenario", scenario);
      await execute((copy?.output as Scenario) ?? scenario, journal);
      await journal.put("$done", true);
    },

    async *unfinished(): AsyncGenerator<{ id: string; scenario: Scenario }> {
      for await (const { name } of Deno.readDir(dir)) {
        if (!name.endsWith(".jsonl")) continue;
        const id = name.slice(0, -".jsonl".length);
        const journal = await openJournal(path(id));
        const copy = await journal.get("$scenario");
        if (copy && !await journal.get("$done")) {
          yield { id, scenario: copy.output as Scenario };
        }
      }
    },
  };
}

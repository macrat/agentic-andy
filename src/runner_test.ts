import { assertEquals } from "@std/assert";
import type { Journal } from "./journal.ts";
import type { Op } from "./ops/op.ts";
import { run } from "./runner.ts";
import type { Scenario } from "./scenario.ts";

const scenario: Scenario = {
  name: "notify",
  steps: [
    { id: "list", op: "list" },
    {
      id: "each",
      foreach: { $ref: "list" },
      as: "row",
      steps: [{
        id: "check",
        if: { eq: [{ $ref: "row.urgent" }, true] },
        then: [{
          id: "send",
          op: "send",
          args: { to: { $ref: "row.name" }, password: { $secret: "pw" } },
        }],
      }],
    },
  ],
};

Deno.test("参照・if・foreach・秘密情報を解決して操作を呼ぶ", async () => {
  const sent: unknown[] = [];
  await run(scenario, options(sent, memoryJournal()));
  assertEquals(sent, [{ to: "a", password: "pw-value" }]);
});

Deno.test("記録済みのステップは再開時に飛ばす", async () => {
  const sent: unknown[] = [];
  const journal = memoryJournal();
  await run(scenario, options(sent, journal));
  await run(scenario, options(sent, journal));
  assertEquals(sent.length, 1);
});

const rows = [{ name: "a", urgent: true }, { name: "b", urgent: false }];

function options(sent: unknown[], journal: Journal) {
  const ops: Record<string, Op> = {
    list: () => Promise.resolve(rows),
    send: (args) => {
      sent.push(args);
      return Promise.resolve("ok");
    },
  };
  const secrets = (name: string) => Promise.resolve(`${name}-value`);
  return { ops, journal, secrets, workdir: "." };
}

function memoryJournal(): Journal {
  const entries = new Map<string, unknown>();
  return {
    get: (key) =>
      Promise.resolve(
        entries.has(key) ? { output: entries.get(key) } : undefined,
      ),
    put: (key, output) => {
      entries.set(key, output);
      return Promise.resolve();
    },
  };
}

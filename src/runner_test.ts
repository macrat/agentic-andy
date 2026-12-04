import { assertEquals, assertRejects } from "@std/assert";
import { type Journal, memoryJournal } from "./journal.ts";
import type { Op, OpContext } from "./ops/op.ts";
import { deadline, run } from "./runner.ts";
import type { Scenario } from "./scenario.ts";

const notify: Scenario = {
  name: "notify",
  steps: [
    { id: "list", op: "mcp", args: { server: "crm", tool: "list" } },
    {
      id: "each",
      foreach: { $ref: "list" },
      as: "row",
      steps: [{
        id: "check",
        if: { $eq: [{ $ref: "row.urgent" }, true] },
        then: [{
          id: "send",
          op: "browser.click",
          args: {
            selector: { $ref: "row.name" },
            fill: { "#pw": { $secret: "pw" } },
          },
        }],
      }],
    },
  ],
};

Deno.test("参照・if・foreach・秘密情報を解決して操作を呼ぶ", async () => {
  const { calls, options } = setup();
  await run(notify, options);
  assertEquals(calls.filter((c) => c.op === "browser.click"), [
    {
      op: "browser.click",
      args: { selector: "a", fill: { "#pw": "pw-value" } },
    },
  ]);
});

Deno.test("操作のエラーメッセージから秘密情報の値を伏せる", async () => {
  const { options } = setup();
  options.ops["browser.click"] = ({ fill }) =>
    Promise.reject(new Error(`failed: ${JSON.stringify(fill)}`));
  const error = await assertRejects(() => run(notify, options));
  assertEquals(
    (error as Error).message,
    'each[0].check.send: failed: {"#pw":"***"}',
  );
});

Deno.test("記録済みのステップは再開時に飛ばす", async () => {
  const { calls, options } = setup();
  await run(notify, options);
  await run(notify, options);
  assertEquals(calls.length, 2);
});

Deno.test("while と変数で数え、関数の出力を受け取り、output を返す", async () => {
  const { options } = setup();
  const output = await run({
    name: "count",
    vars: { n: 0, seen: [] },
    functions: {
      double: {
        params: { x: {} },
        steps: [],
        output: { $add: [{ $ref: "x" }, { $ref: "x" }] },
      },
    },
    steps: [{
      id: "loop",
      while: { $lt: [{ $ref: "n" }, 3] },
      steps: [
        { id: "d", call: "double", args: { x: { $ref: "n" } } },
        {
          id: "next",
          set: {
            n: { $add: [{ $ref: "n" }, 1] },
            seen: { $concat: [{ $ref: "seen" }, [{ $ref: "d" }]] },
          },
        },
      ],
    }],
    output: { $ref: "seen" },
  }, options);
  assertEquals(output, [0, 2, 4]);
});

Deno.test("foreach の while で途中で止め、concurrency で同時に動かす", async () => {
  const { options } = setup();
  const scenario = (concurrency: number): Scenario => ({
    name: "limit",
    vars: { n: 0 },
    steps: [{
      id: "each",
      foreach: [1, 2, 3, 4, 5],
      as: "i",
      while: { $lt: [{ $ref: "n" }, 2] },
      concurrency,
      steps: [
        { id: "work", op: "mcp", args: { server: "s", tool: "t" } },
        { id: "inc", set: { n: { $add: [{ $ref: "n" }, 1] } } },
      ],
    }],
    output: { $ref: "n" },
  });
  assertEquals(await run(scenario(1), options), 2);
  assertEquals(
    await run(scenario(3), { ...options, journal: memoryJournal() }),
    3,
  );
});

Deno.test("try のエラーを catch で受け、fail はステップの位置付きで止める", async () => {
  const { options } = setup();
  const output = await run({
    name: "errors",
    vars: { message: "" },
    steps: [{
      id: "t",
      try: [{ id: "boom", fail: "壊れた" }],
      as: "error",
      catch: [{ id: "keep", set: { message: { $ref: "error" } } }],
    }],
    output: { $ref: "message" },
  }, options);
  assertEquals(output, "t.boom: 壊れた");
  await assertRejects(
    () => run({ name: "x", steps: [{ id: "stop", fail: "止める" }] }, options),
    Error,
    "stop: 止める",
  );
});

Deno.test("待ちの期限は記録し、再開時は残りだけ待つ", async () => {
  const { options } = setup();
  await run({ name: "w", steps: [{ id: "pause", wait: "PT0S" }] }, options);
  assertEquals(typeof (await options.journal.get("pause"))?.output, "string");
});

Deno.test("日や月の単位の期間も期限にできる", () => {
  const now = Temporal.Instant.from("2026-01-31T00:00:00Z");
  assertEquals(deadline("P30D", now), "2026-03-02T00:00:00Z");
  assertEquals(deadline("P1M", now), "2026-02-28T00:00:00Z");
  assertEquals(deadline("PT1H30M", now), "2026-01-31T01:30:00Z");
});

function setup() {
  const calls: { op: string; args: unknown }[] = [];
  const rows = [{ name: "a", urgent: true }, { name: "b", urgent: false }];
  const record = (op: string): Op => (args) => {
    calls.push({ op, args });
    return Promise.resolve(op === "mcp" ? rows : "ok");
  };
  const journal: Journal = memoryJournal();
  const options = {
    ops: { mcp: record("mcp"), "browser.click": record("browser.click") },
    journal,
    secrets: (name: string) => Promise.resolve(`${name}-value`),
    context: { workdir: "." } as OpContext,
  };
  return { calls, options };
}

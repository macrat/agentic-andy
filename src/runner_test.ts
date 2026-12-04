import { assert, assertEquals, assertRejects } from "@std/assert";
import { memoryJournal } from "./journal.ts";
import type { SecretInput } from "./ops/op.ts";
import type { RunOptions } from "./runner.ts";
import { deadline, run } from "./runner.ts";
import type { Scenario } from "./scenario.ts";

const mcp = (id: string, args: Record<string, unknown> = {}) =>
  ({ id, op: "mcp", args: { server: "s", tool: "t", args } }) as Scenario[
    "steps"
  ][number];

Deno.test("参照・if・foreach・秘密情報を解決し、記録済みの操作は再開時に飛ばす", async () => {
  const { calls, options } = setup();
  const scenario: Scenario = {
    name: "notify",
    steps: [
      mcp("list"),
      {
        id: "each",
        foreach: { $ref: "list" },
        as: "row",
        steps: [{
          id: "check",
          if: { $ref: "row.urgent" },
          then: [{
            id: "send",
            op: "browser.click",
            args: {
              selector: { $ref: "row.name" },
              fill: { "#pw": { $secret: "pw" } },
            },
          }],
          output: { $ref: "row.urgent" },
        }],
        output: { $ref: "check" },
      },
    ],
    output: { $ref: "each" },
  };
  assertEquals(await run(scenario, options), [true, false]);
  assertEquals(await run(scenario, options), [true, false]);
  assertEquals(calls.filter((c) => c.op === "browser.click"), [
    {
      op: "browser.click",
      args: { selector: "a", fill: { "#pw": "pw@https://a.example" } },
    },
  ]);
  assertEquals(calls.length, 2);
});

Deno.test("データに紛れた $secret は保管庫の値に置き換えない", async () => {
  const { calls, options } = setup();
  options.ops.mcp = { run: () => Promise.resolve({ $secret: "pw" }) };
  await run({
    name: "inject",
    steps: [
      mcp("page"),
      {
        id: "send",
        op: "browser.click",
        args: { selector: "#a", fill: { "#b": { $ref: "page" } } },
      },
    ],
  }, options);
  assertEquals(calls, [{
    op: "browser.click",
    args: { selector: "#a", fill: { "#b": { $secret: "pw" } } },
  }]);
});

Deno.test("外に影響が残る操作は、記録の前に止まったら再開時に動かさない", async () => {
  const { calls, options } = setup();
  const entries = new Map<string, unknown>();
  const journal = memoryJournal(entries);
  const scenario: Scenario = { name: "crash", steps: [mcp("send")] };
  const crashing = {
    get: journal.get,
    put: (key: string, output: unknown) =>
      key.endsWith("!")
        ? journal.put(key, output)
        : Promise.reject(new Error("落ちた")),
  };
  await assertRejects(
    () => run(scenario, { ...options, journal: crashing }),
    Error,
    "落ちた",
  );
  await assertRejects(
    () => run(scenario, { ...options, journal }),
    Error,
    "send: 前回は動いたかどうか分からないまま止まりました",
  );
  assertEquals(calls.length, 1);

  const started = [...entries.keys()].find((k) => k.endsWith("!"))!;
  await journal.put(started, false);
  await run(scenario, { ...options, journal });
  assertEquals(calls.length, 2);
});

Deno.test("外に影響が残る操作は、エラーで終わったら再開時に動かし直す", async () => {
  const { calls, options } = setup();
  const journal = memoryJournal(new Map());
  const scenario: Scenario = { name: "retry", steps: [mcp("send")] };
  await assertRejects(
    () => run(scenario, { ...options, journal, ops: {} }),
    Error,
    "未実装の操作です",
  );
  await run(scenario, { ...options, journal });
  assertEquals(calls.length, 1);
});

Deno.test("while は状態を受け継ぎ、関数の出力を受け取る", async () => {
  const { options } = setup();
  const output = await run({
    name: "count",
    functions: {
      double: {
        params: { x: {} },
        steps: [],
        output: { $add: [{ $ref: "x" }, { $ref: "x" }] },
      },
    },
    steps: [{
      id: "loop",
      while: { $lt: [{ $ref: "s.n" }, 3] },
      state: { n: 0, seen: [] },
      as: "s",
      steps: [{ id: "d", call: "double", args: { x: { $ref: "s.n" } } }],
      next: {
        n: { $add: [{ $ref: "s.n" }, 1] },
        seen: { $flatten: [{ $ref: "s.seen" }, [{ $ref: "d" }]] },
      },
    }],
    output: { $ref: "loop.seen" },
  }, options);
  assertEquals(output, [0, 2, 4]);
});

Deno.test("要素が変わっても、記録は要素の中身で引く", async () => {
  const { calls, options } = setup();
  const scenario = (items: string[]): Scenario => ({
    name: "items",
    steps: [{
      id: "each",
      foreach: items,
      as: "x",
      steps: [mcp("send", { x: { $ref: "x" } })],
    }],
  });
  await run(scenario(["a", "b"]), options);
  await run(scenario(["c", "a", "b"]), options);
  assertEquals(calls.map((c) => (c.args as { args: { x: string } }).args.x), [
    "a",
    "b",
    "c",
  ]);
});

Deno.test("並列の foreach は失敗したら新しい回を始めない", async () => {
  const { calls, options } = setup();
  const failing = {
    ...options,
    ops: {
      ...options.ops,
      fail: { run: () => Promise.reject(new Error("壊れた")) },
    },
  };
  await assertRejects(
    () =>
      run({
        name: "p",
        steps: [{
          id: "each",
          foreach: [1, 2, 3, 4, 5],
          as: "i",
          concurrency: 2,
          steps: [{
            id: "branch",
            if: { $eq: [{ $ref: "i" }, 1] },
            then: [{ id: "boom", op: "llm", args: { prompt: "x" } }],
            else: [mcp("work", { i: { $ref: "i" } })],
          }],
        }],
      }, { ...failing, ops: { ...failing.ops, llm: failing.ops.fail } }),
    Error,
    "each[",
  );
  assert(calls.length < 4, "失敗のあとも新しい回を始めた");
});

Deno.test("try は結果を返して記録し、fail はステップの位置付きで止める", async () => {
  const { options } = setup();
  const scenario: Scenario = {
    name: "errors",
    steps: [
      { id: "bad", try: [{ id: "boom", fail: "壊れた" }] },
      { id: "good", try: [mcp("x")], output: 1 },
    ],
    output: [{ $ref: "bad" }, { $ref: "good" }],
  };
  assertEquals(await run(scenario, options), [
    { ok: false, error: "bad.boom: 壊れた" },
    { ok: true, value: 1 },
  ]);
  await assertRejects(
    () => run({ name: "x", steps: [{ id: "stop", fail: "止める" }] }, options),
    Error,
    "stop: 止める",
  );
  await assertRejects(
    () => run({ name: "x", steps: [], output: { $ref: "nope" } }, options),
    Error,
    "output: 未定義の参照です",
  );
});

Deno.test("日や月の単位の期間も期限にできる", () => {
  const now = Temporal.Instant.from("2026-01-31T00:00:00Z");
  assertEquals(deadline("P30D", now), "2026-03-02T00:00:00Z");
  assertEquals(deadline("P1M", now), "2026-02-28T00:00:00Z");
  assertEquals(deadline("PT1H30M", now), "2026-01-31T01:30:00Z");
});

Deno.test("操作のエラーメッセージから、引いた秘密情報の値を伏せる", async () => {
  const { options } = setup();
  options.ops["browser.click"] = {
    async run({ fill }) {
      const input = (fill as Record<string, SecretInput>)["#pw"];
      throw new Error(`failed: ${await input("https://a.example")}`);
    },
  };
  const error = await assertRejects(() =>
    run({
      name: "leak",
      origins: ["https://a.example"],
      steps: [{
        id: "send",
        op: "browser.click",
        args: { selector: "#a", fill: { "#pw": { $secret: "pw" } } },
      }],
    }, options)
  );
  assertEquals((error as Error).message, "send: failed: ***");
});

function setup() {
  const calls: { op: string; args: unknown }[] = [];
  const rows = [{ name: "a", urgent: true }, { name: "b", urgent: false }];
  const record = (op: string) => async (args: Record<string, unknown>) => {
    const fill = args.fill as Record<string, unknown> | undefined;
    for (const [field, value] of Object.entries(fill ?? {})) {
      if (typeof value === "function") {
        fill![field] = await value("https://a.example");
      }
    }
    calls.push({ op, args });
    return op === "mcp" ? rows : "ok";
  };
  const options: RunOptions<null> = {
    ops: {
      mcp: { run: record("mcp"), effect: true },
      "browser.click": { run: record("browser.click"), effect: true },
    },
    journal: memoryJournal(),
    secrets: (origin, name) => Promise.resolve(`${name}@${origin}`),
    context: null,
  };
  return { calls, options };
}

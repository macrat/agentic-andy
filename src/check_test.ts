import { assertEquals } from "@std/assert";
import { check, parse } from "./check.ts";
import type { Scenario } from "./scenario.ts";

const read = (id: string, path: unknown = "a") =>
  ({ id, op: "file.read", args: { path } }) as Scenario["steps"][number];

Deno.test("名前の重複・見えない参照・関数の誤りと再帰を挙げる", () => {
  const scenario: Scenario = {
    name: "x",
    params: { n: {} },
    functions: {
      f: { params: { a: {} }, steps: [] },
      g: { steps: [{ id: "back", call: "h" }] },
      h: { steps: [{ id: "again", call: "g" }] },
    },
    steps: [
      read("n"),
      { id: "branch", if: true, then: [read("inner")] },
      read("late", { $ref: "inner" }),
      read("typo", { $ref: "nothing" }),
      { id: "c1", call: "f" },
      { id: "c2", call: "nope" },
    ],
  };
  assertEquals(check(scenario), [
    "n: 名前が重複しています",
    "late: inner はここから見えない。内側のブロックの値は foreach の output・while の next・関数の output で外へ渡す",
    "typo: 未定義の名前です: nothing",
    "c1: 引数は a です",
    "c2: 未定義の関数です: nope",
    "g: 関数は自分を呼べない",
    "h: 関数は自分を呼べない",
  ]);
});

Deno.test("要素名と状態名は内側でだけ、ブロックの output からは中の出力が見える", () => {
  const scenario: Scenario = {
    name: "x",
    steps: [
      {
        id: "each",
        foreach: [1],
        as: "item",
        steps: [read("r", { $ref: "item" })],
        output: { $ref: "r" },
      },
      {
        id: "loop",
        while: { $lt: [{ $ref: "s" }, 3] },
        state: 0,
        as: "s",
        steps: [read("t", { $ref: "each" })],
        next: { $add: [{ $ref: "s" }, { $len: { $ref: "t" } }] },
      },
      { id: "c", fail: { $ref: "item" } },
    ],
  };
  assertEquals(check(scenario), ["c: 未定義の名前です: item"]);
});

Deno.test("ブラウザは origins の中だけ、並列の foreach の中では使えない", () => {
  const open = (id: string, url: unknown) =>
    ({ id, op: "browser.open", args: { url } }) as Scenario["steps"][number];
  const base = {
    name: "x",
    functions: { f: { steps: [open("o", "https://a.example/x")] } },
  };
  assertEquals(check({ ...base, steps: [open("a", "https://a.example/")] }), [
    "a: ブラウザ操作には origins が要る",
    "f: o: ブラウザ操作には origins が要る",
  ]);
  assertEquals(
    check({
      ...base,
      origins: ["https://a.example"],
      steps: [
        open("a", "https://b.example/"),
        {
          id: "p",
          foreach: [1, 2],
          as: "i",
          concurrency: 2,
          steps: [{ id: "c", call: "f" }],
        },
      ],
    }),
    [
      "a: https://b.example/ は origins の外です",
      "p: concurrency が 2 以上の foreach の中ではブラウザを使えない",
    ],
  );
});

Deno.test("形の誤りは、意図したらしい形の誤りだけを場所付きで返す", () => {
  const errors = (step: unknown) => {
    const result = parse({ name: "x", steps: [step] });
    return "errors" in result ? result.errors : [];
  };
  assertEquals(errors({ id: "a", op: "file.read", args: { pth: "a" } }), [
    "steps[0].args.path: 無効な入力: stringが期待されましたが、undefinedが入力されました",
    'steps[0].args: 認識されていないキー: "pth"',
  ]);
  assertEquals(errors({ id: "a", foreach: [], steps: [] }), [
    "steps[0].as: 無効な入力: stringが期待されましたが、undefinedが入力されました",
  ]);
  assertEquals(
    errors({ id: "a", op: "llm", args: { prompt: { $secret: "pw" } } }),
    [
      "steps[0].args.prompt.$secret: `$` で始まるキーは演算子だけ。JSON Schema の $ref・$defs も使えないので展開して書く。$secret は browser.click の fill の値にだけ書ける",
    ],
  );
  assertEquals(errors({ id: "a", op: "shell", args: {} }).length, 1);
});

Deno.test("params は JSON Schema として読め、定期起動するシナリオは持てない", () => {
  assertEquals(
    check({
      name: "x",
      schedule: "0 9 * * *",
      params: { n: { type: "number" } },
      steps: [],
    }),
    ["schedule: 定期起動するシナリオは params を持てない"],
  );
  assertEquals(
    check({ name: "x", params: { n: { type: 1 } }, steps: [] }).length,
    1,
  );
});

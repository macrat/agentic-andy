import { assertEquals } from "@std/assert";
import { check, parse } from "./check.ts";
import type { Scenario } from "./scenario.ts";

Deno.test("名前の重複・見えない参照・変数でない代入・関数の誤りを挙げる", () => {
  const scenario: Scenario = {
    name: "x",
    vars: { n: 0 },
    functions: { f: { params: { a: {} }, steps: [] } },
    steps: [
      { id: "n", op: "file.read", args: { path: "a" } },
      {
        id: "branch",
        if: true,
        then: [{ id: "inner", op: "file.read", args: { path: "b" } }],
      },
      { id: "late", op: "file.read", args: { path: { $ref: "inner" } } },
      { id: "assign", set: { late: 1 } },
      { id: "c1", call: "f" },
      { id: "c2", call: "g" },
    ],
  };
  assertEquals(check(scenario), [
    "n: 名前が重複しています",
    "late: 見えない名前を参照しています: inner",
    "assign: 変数ではありません: late",
    "c1: 引数は a です",
    "c2: 未定義の関数です: g",
  ]);
});

Deno.test("要素名とエラー名は内側のブロックでだけ見える", () => {
  const scenario: Scenario = {
    name: "x",
    steps: [
      {
        id: "each",
        foreach: [1],
        as: "item",
        steps: [{
          id: "t",
          try: [{ id: "a", fail: { $ref: "item" } }],
          as: "error",
          catch: [{ id: "b", fail: { $ref: "error" } }],
        }],
      },
      { id: "c", fail: { $ref: "item" } },
    ],
  };
  assertEquals(check(scenario), ["c: 見えない名前を参照しています: item"]);
});

Deno.test("形の誤りは、意図したらしい形の誤りだけを場所付きで返す", () => {
  const errors = (step: unknown) => parse({ name: "x", steps: [step] }).errors;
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
      "steps[0].args.prompt.$secret: `$` で始まるキーは演算子だけ。$secret は browser.click の fill の値にだけ書ける",
    ],
  );
  assertEquals(errors({ id: "a", op: "shell", args: {} }).length, 1);
});

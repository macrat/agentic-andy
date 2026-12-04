import { assertEquals, assertThrows } from "@std/assert";
import { evaluate, refsIn } from "./value.ts";

Deno.test("参照と演算を入れ子の中まで評価する", () => {
  const scope = { row: { name: "a", n: 2 }, list: [1] };
  assertEquals(
    evaluate({
      to: [{ $ref: "row.name" }],
      big: { $gte: [{ $ref: "row.n" }, 2] },
      ok: { $and: [true, { $not: false }] },
      next: { $add: [{ $ref: "row.n" }, 1] },
      text: { $concat: ["n=", { $ref: "row.n" }, { a: 1 }] },
      list: { $concat: [{ $ref: "list" }, [2]] },
      len: { $len: { $ref: "list" } },
    }, scope),
    {
      to: ["a"],
      big: true,
      ok: true,
      next: 3,
      text: 'n=2{"a":1}',
      list: [1, 2],
      len: 1,
    },
  );
});

Deno.test("型の合わない演算と未定義の参照はエラーにする", () => {
  assertThrows(() => evaluate({ $ref: "toString" }, {}));
  assertThrows(() => evaluate({ $lt: [1, "2"] }, {}));
  assertThrows(() => evaluate({ $not: 1 }, {}));
});

Deno.test("値が読む参照と秘密情報を挙げる", () => {
  assertEquals(refsIn({ a: { $ref: "x.y" }, b: [{ $secret: "s" }, 1] }), [
    "x.y",
    "$secret:s",
  ]);
});

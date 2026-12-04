import { assertEquals, assertThrows } from "@std/assert";
import { evaluate, refsIn, secretsIn } from "./value.ts";

Deno.test("参照と演算を入れ子の中まで評価する", () => {
  const scope = { row: { name: "a", n: 2 }, list: [1] };
  assertEquals(
    evaluate({
      to: [{ $ref: "row.name" }],
      big: { $gte: [{ $ref: "row.n" }, 2] },
      ok: { $and: [true, { $not: false }] },
      lazy: { $or: [true, { $ref: "missing" }] },
      pick: { $if: [false, { $ref: "missing" }, "b"] },
      same: { $eq: [{ $ref: "list" }, [1]] },
      next: { $add: [{ $ref: "row.n" }, 1] },
      text: { $concat: ["n=", { $ref: "row.n" }, { a: 1 }] },
      list: { $flatten: [{ $ref: "list" }, [2]] },
      joined: { $join: [["a", "b"], ","] },
      at: [{ $at: [{ $ref: "list" }, 0] }, { $at: [{ $ref: "list" }, 5] }],
      len: { $len: { $ref: "list" } },
      q: { $urlencode: "a b&c" },
    }, scope),
    {
      to: ["a"],
      big: true,
      ok: true,
      lazy: true,
      pick: "b",
      same: true,
      next: 3,
      text: 'n=2{"a":1}',
      list: [1, 2],
      joined: "a,b",
      at: [1, null],
      len: 1,
      q: "a%20b%26c",
    },
  );
});

Deno.test("型の合わない演算と未定義の参照はエラーにする", () => {
  assertThrows(() => evaluate({ $ref: "toString" }, {}));
  assertThrows(
    () => evaluate({ $ref: "row.nope" }, { row: {} }),
    Error,
    "row に nope がありません",
  );
  assertThrows(() => evaluate({ $lt: [1, "2"] }, {}));
  assertThrows(() => evaluate({ $not: 1 }, {}));
});

Deno.test("値が読む名前と秘密情報を挙げる", () => {
  const value = { a: { $ref: "x.y" }, b: [{ $secret: "s" }, 1] };
  assertEquals(refsIn(value), ["x"]);
  assertEquals(secretsIn(value), ["s"]);
});

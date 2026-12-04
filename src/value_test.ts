import { assertEquals, assertRejects } from "@std/assert";
import { refsIn, resolve } from "./value.ts";

const secrets = (name: string) => Promise.resolve(`${name}-value`);

Deno.test("参照と秘密情報を入れ子の中まで解決する", async () => {
  assertEquals(
    await resolve(
      { to: [{ $ref: "row.name" }], pw: { $secret: "site" } },
      { row: { name: "a" } },
      secrets,
    ),
    { to: ["a"], pw: "site-value" },
  );
});

Deno.test("出力にない名前の参照はエラーにする", async () => {
  await assertRejects(() => resolve({ $ref: "toString" }, {}, secrets));
});

Deno.test("値が読む参照と秘密情報を挙げる", () => {
  assertEquals(refsIn({ a: { $ref: "x.y" }, b: [{ $secret: "s" }, 1] }), [
    "x.y",
    "$secret:s",
  ]);
});

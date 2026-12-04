import { assertEquals } from "@std/assert";
import { flows } from "./flows.ts";

Deno.test("操作ごとに渡すデータの参照を一覧にする", () => {
  assertEquals(
    flows([
      { id: "login", op: "browser.login", args: { pw: { $secret: "site" } } },
      {
        id: "each",
        foreach: [1, 2],
        as: "n",
        steps: [{
          id: "save",
          op: "file.write",
          args: { text: { $ref: "n" } },
        }],
      },
    ]),
    [
      { step: "login", op: "browser.login", reads: ["$secret:site"] },
      { step: "save", op: "file.write", reads: ["n"] },
    ],
  );
});

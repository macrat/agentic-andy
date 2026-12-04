import { assertEquals } from "@std/assert";
import { flows } from "./flows.ts";

Deno.test("関数の中も含め、操作ごとに渡すデータの参照を一覧にする", () => {
  assertEquals(
    flows({
      name: "x",
      functions: {
        login: {
          steps: [{
            id: "pw",
            op: "browser.fill",
            args: { selector: "#pw", value: { $secret: "site" } },
          }],
        },
      },
      steps: [
        { id: "login", call: "login" },
        {
          id: "each",
          foreach: [1, 2],
          as: "n",
          steps: [{
            id: "save",
            op: "file.write",
            args: { path: "a", content: { $concat: [{ $ref: "n" }] } },
          }],
        },
      ],
    }),
    [
      { step: "save", op: "file.write", reads: ["n"] },
      { step: "pw", op: "browser.fill", reads: ["$secret:site"] },
    ],
  );
});

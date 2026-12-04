import { assertEquals } from "@std/assert";
import { flows } from "./flows.ts";

Deno.test("出どころを関数・while・try・条件を通して推移的に辿る", () => {
  assertEquals(
    flows({
      name: "x",
      params: { q: {} },
      functions: {
        send: {
          params: { body: {} },
          steps: [{
            id: "post",
            op: "mcp",
            args: {
              server: "slack",
              tool: "post",
              args: { text: { $ref: "body" } },
            },
          }],
        },
      },
      steps: [
        { id: "secret", op: "file.read", args: { path: "a" } },
        {
          id: "loop",
          while: { $lt: [{ $len: { $ref: "s" } }, 3] },
          state: "",
          as: "s",
          steps: [{
            id: "page",
            op: "browser.read",
            args: { selector: { $ref: "q" } },
          }],
          next: { $concat: [{ $ref: "s" }, { $ref: "page" }] },
        },
        {
          id: "t",
          try: [{ id: "boom", fail: { $ref: "secret" } }],
        },
        {
          id: "check",
          if: { $ref: "t.ok" },
          then: [{ id: "c", call: "send", args: { body: { $ref: "loop" } } }],
        },
      ],
    }),
    [
      { step: "secret", to: "file.read", from: [] },
      {
        step: "page",
        to: "browser.read",
        from: ["browser.read:page", "param:q"],
      },
      {
        step: "c.post",
        to: "mcp:slack/post",
        from: ["browser.read:page", "file.read:secret", "param:q"],
      },
    ],
  );
});

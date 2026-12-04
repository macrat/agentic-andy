import { assert, assertEquals } from "@std/assert";
import { z } from "zod";
import { check } from "./check.ts";
import { Scenario } from "./scenario.ts";

const examples = new URL("../examples/", import.meta.url);

for await (const entry of Deno.readDir(examples)) {
  Deno.test(`例 ${entry.name} はスキーマと決まりを満たす`, async () => {
    const json = JSON.parse(
      await Deno.readTextFile(new URL(entry.name, examples)),
    );
    assertEquals(check(Scenario.parse(json)), []);
  });
}

Deno.test("JSON Schema に変換できる", () => {
  assert(JSON.stringify(z.toJSONSchema(Scenario)).includes('"$secret"'));
});

const invalid: [string, unknown][] = [
  ["秘密情報を LLM に渡す", {
    id: "a",
    op: "llm",
    args: { prompt: { $secret: "pw" } },
  }],
  ["秘密情報を式の中で使う", {
    id: "a",
    op: "browser.click",
    args: { selector: "#a", fill: { "#b": { $concat: [{ $secret: "pw" }] } } },
  }],
  ["MCP の送り先を式にする", {
    id: "a",
    op: "mcp",
    args: { server: { $ref: "x" }, tool: "t" },
  }],
  ["未知の演算子", {
    id: "a",
    op: "file.read",
    args: { path: { $join: ["a"] } },
  }],
  ["未知のキー", { id: "a", op: "file.read", args: { path: "a" }, retry: 3 }],
  ["未知の操作", { id: "a", op: "shell", args: {} }],
  ["期間でない待ち", { id: "a", wait: "3 days" }],
];

for (const [title, step] of invalid) {
  Deno.test(`書けない: ${title}`, () => {
    const result = Scenario.safeParse({ name: "x", steps: [step] });
    assert(!result.success);
  });
}

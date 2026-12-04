import { assertEquals, assertRejects } from "@std/assert";
import { fromFileUrl } from "@std/path";
import { mcpOps, mcpSession } from "./mcp.ts";

Deno.test("設定した名前のサーバーを秘密情報を渡して起動し、ツールの結果を返す", async () => {
  const mcp = mcpSession({
    test: {
      command: Deno.execPath(),
      args: [
        "run",
        "--allow-env=TOKEN",
        fromFileUrl(import.meta.resolve("./mcp_test_server.ts")),
      ],
      env: { TOKEN: { $secret: "token" } },
    },
  }, (name) => Promise.resolve(`${name}-value`));
  const call = (args: Record<string, unknown>) =>
    mcpOps(mcp).mcp(args, { workdir: "." });
  try {
    assertEquals(
      await call({ server: "test", tool: "echo", args: { n: 1 } }),
      { args: { n: 1 }, token: "token-value" },
    );
    await assertRejects(
      () => call({ server: "test", tool: "fail" }),
      Error,
      "失敗",
    );
    await assertRejects(
      () => call({ server: "nope", tool: "echo" }),
      Error,
      "未設定の MCP サーバーです: nope",
    );
  } finally {
    await mcp.close();
  }
});

// テスト用の MCP サーバー。echo ツールは引数と環境変数 TOKEN を structuredContent で返し、fail ツールはエラーを返す。
import { TextLineStream } from "@std/streams";

const send = (message: unknown) =>
  Deno.stdout.write(new TextEncoder().encode(JSON.stringify(message) + "\n"));

const lines = Deno.stdin.readable.pipeThrough(new TextDecoderStream())
  .pipeThrough(new TextLineStream());
for await (const line of lines) {
  const { id, method, params } = JSON.parse(line);
  if (method === "initialize") {
    await send({
      jsonrpc: "2.0",
      id,
      result: {
        protocolVersion: params.protocolVersion,
        capabilities: { tools: {} },
        serverInfo: { name: "test", version: "0" },
      },
    });
  } else if (method === "tools/call") {
    const { name, arguments: args } = params;
    await send({
      jsonrpc: "2.0",
      id,
      result: name === "echo"
        ? {
          content: [],
          structuredContent: { args, token: Deno.env.get("TOKEN") },
        }
        : { content: [{ type: "text", text: "失敗" }], isError: true },
    });
  }
}

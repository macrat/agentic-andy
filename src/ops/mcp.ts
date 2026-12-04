import { createMCPClient, type MCPClient } from "@ai-sdk/mcp";
import { StdioMCPTransport } from "@ai-sdk/mcp/mcp-stdio";
import { z } from "zod";
import type { Op } from "./op.ts";

/** シナリオが名前で指す MCP サーバーの、起動するコマンドか URL。 */
const McpServers = z.record(
  z.string(),
  z.union([
    z.strictObject({
      command: z.string(),
      args: z.array(z.string()).optional(),
      env: z.record(z.string(), z.string()).optional(),
    }),
    z.strictObject({
      url: z.url(),
      headers: z.record(z.string(), z.string()).optional(),
    }),
  ]),
);
export type McpServers = z.infer<typeof McpServers>;

/** ファイルがなければ、MCP サーバーはないものとする。 */
export async function mcpServersFromFile(path: string): Promise<McpServers> {
  try {
    return McpServers.parse(JSON.parse(await Deno.readTextFile(path)));
  } catch (error) {
    if (error instanceof Deno.errors.NotFound) return {};
    throw error;
  }
}

/** 1 回の実行の中で、使ったサーバーにだけつなぎ、つないだものを使い回す。 */
export function mcpSession(servers: McpServers) {
  const clients = new Map<string, Promise<MCPClient>>();
  return {
    async client(server: string): Promise<MCPClient> {
      const config = servers[server];
      if (!config) throw new Error(`未設定の MCP サーバーです: ${server}`);
      let client = clients.get(server);
      if (!client) {
        client = createMCPClient({
          transport: "url" in config
            ? { type: "http", ...config }
            : new StdioMCPTransport(config),
        });
        clients.set(server, client);
      }
      return await client;
    },
    async close() {
      await Promise.allSettled(
        [...clients.values()].map((c) => c.then((client) => client.close())),
      );
    },
  };
}

export const mcpOps = (
  session: ReturnType<typeof mcpSession>,
): Record<string, Op> => ({
  mcp: async ({ server, tool, args }) => {
    const client = await session.client(String(server));
    const result = await client.callTool({
      name: String(tool),
      arguments: args as Record<string, unknown> | undefined,
    });
    if (result.isError) throw new Error(JSON.stringify(result.content));
    return result.structuredContent ?? result.content;
  },
});

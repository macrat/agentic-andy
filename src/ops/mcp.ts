import { createMCPClient, type MCPClient } from "@ai-sdk/mcp";
import { StdioMCPTransport } from "@ai-sdk/mcp/mcp-stdio";
import { z } from "zod";
import { ExprObject, Secret } from "../expr.ts";
import type { Secrets } from "../secrets.ts";
import type { Op } from "./op.ts";

/** 秘密情報は保管庫の名前で書き、つなぐときにサーバーのオリジンで引く。 */
const Values = z.record(z.string(), z.union([z.string(), Secret]));

/** シナリオが名前で指す MCP サーバーの、起動するコマンドか URL。 */
const McpServers = z.record(
  z.string(),
  z.union([
    z.strictObject({
      command: z.string(),
      origin: z.url().optional().describe(
        "サーバーがつなぐ先。env の秘密情報はこのオリジンで引く",
      ),
      args: z.array(z.string()).optional(),
      env: Values.optional(),
    }),
    z.strictObject({
      url: z.url(),
      headers: Values.optional(),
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
export function mcpSession(servers: McpServers, secrets: Secrets) {
  const clients = new Map<string, Promise<MCPClient>>();
  return {
    async client(server: string): Promise<MCPClient> {
      const config = servers[server];
      if (!config) throw new Error(`未設定の MCP サーバーです: ${server}`);
      let client = clients.get(server);
      if (!client) {
        client = connect(config, secrets);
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

async function connect(
  config: McpServers[string],
  secrets: Secrets,
): Promise<MCPClient> {
  return await createMCPClient({
    transport: "url" in config
      ? {
        type: "http",
        url: config.url,
        headers: await resolve(config.headers, config.url, secrets),
      }
      : new StdioMCPTransport({
        command: config.command,
        args: config.args,
        env: await resolve(config.env, config.origin, secrets),
      }),
  });
}

async function resolve(
  values: z.infer<typeof Values> | undefined,
  origin: string | undefined,
  secrets: Secrets,
): Promise<Record<string, string> | undefined> {
  if (!values) return undefined;
  const secret = (name: string) => {
    if (!origin) {
      throw new Error("秘密情報を使う MCP サーバーには origin が要る");
    }
    return secrets(origin, name);
  };
  return Object.fromEntries(
    await Promise.all(
      Object.entries(values).map(async ([key, value]) => [
        key,
        typeof value === "string" ? value : await secret(value.$secret),
      ]),
    ),
  );
}

export type McpSession = ReturnType<typeof mcpSession>;

export const mcpOps = {
  mcp: {
    args: {
      server: z.string(),
      tool: z.string(),
      args: ExprObject.optional(),
    },
    output: "ツールの structuredContent。なければ content の配列",
    effect: true,
    destination: ({ server, tool }) => `mcp:${server}/${tool}`,
    async run({ server, tool, args }, { mcp }) {
      const client = await mcp.client(String(server));
      const result = await client.callTool({
        name: String(tool),
        arguments: args as Record<string, unknown> | undefined,
      });
      if (result.isError) throw new Error(JSON.stringify(result.content));
      return result.structuredContent ?? result.content;
    },
  },
} satisfies Record<string, Op<{ mcp: McpSession }>>;

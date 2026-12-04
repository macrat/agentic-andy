import { browserOps, type BrowserSession } from "./browser.ts";
import { fileOps } from "./file.ts";
import { llmOps, type Models } from "./llm.ts";
import { mcpOps, type McpSession } from "./mcp.ts";
import type { Op, Workdir } from "./op.ts";
import { pdfOps } from "./pdf.ts";

/** 1 回の実行の中で操作が共有するもの。 */
export type OpContext = Workdir & {
  browser: BrowserSession;
  models: Models;
  mcp: McpSession;
};

export const ops = {
  ...fileOps,
  ...pdfOps,
  ...browserOps,
  ...llmOps,
  ...mcpOps,
} satisfies Record<string, Op<OpContext>>;

export type OpName = keyof typeof ops;

import { browserOps } from "./browser.ts";
import { fileOps } from "./file.ts";
import { llmOps } from "./llm.ts";
import { envModels } from "./models.ts";
import type { Op } from "./op.ts";
import { pdfOps } from "./pdf.ts";

export const ops: Record<string, Op> = {
  ...fileOps,
  ...pdfOps,
  ...llmOps(envModels()),
  ...browserOps,
};

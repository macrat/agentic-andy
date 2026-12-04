import { fileOps } from "./file.ts";
import { llmOps } from "./llm.ts";
import { envModels } from "./models.ts";
import type { Op } from "./op.ts";

export const ops: Record<string, Op> = { ...fileOps, ...llmOps(envModels()) };

import { browserOps } from "./browser.ts";
import { fileOps } from "./file.ts";
import type { Op } from "./op.ts";

export const ops: Record<string, Op> = { ...fileOps, ...browserOps };

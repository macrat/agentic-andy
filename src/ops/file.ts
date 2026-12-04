import { isAbsolute, relative, resolve, SEPARATOR } from "@std/path";
import type { Op } from "./op.ts";

export const fileOps: Record<string, Op> = {
  "file.read": async ({ path }, { workdir }) =>
    await Deno.readTextFile(inside(workdir, String(path))),
  "file.write": async ({ path, text }, { workdir }) => {
    await Deno.writeTextFile(inside(workdir, String(path)), String(text));
  },
};

function inside(workdir: string, path: string): string {
  const full = resolve(workdir, path);
  const rel = relative(workdir, full);
  if (rel === ".." || rel.startsWith(".." + SEPARATOR) || isAbsolute(rel)) {
    throw new Error(`作業フォルダの外です: ${path}`);
  }
  return full;
}

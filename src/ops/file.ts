import {
  basename,
  dirname,
  isAbsolute,
  join,
  relative,
  resolve,
  SEPARATOR,
} from "@std/path";
import { parse } from "@std/csv";
import { text } from "../value.ts";
import type { Op } from "./op.ts";

export const fileOps: Record<string, Op> = {
  "file.read": async ({ path, format }, { workdir }) => {
    const raw = await Deno.readTextFile(await inside(workdir, String(path)));
    if (format === "json") return JSON.parse(raw);
    if (format === "csv") return parse(raw, { skipFirstRow: true });
    return raw;
  },
  "file.write": async ({ path, content, append }, { workdir }) => {
    const target = await inside(workdir, String(path));
    await Deno.writeTextFile(target, text(content), {
      append: append === true,
    });
  },
};

/** シンボリックリンクを辿った先が作業フォルダの中にあるときだけ、その実パスを返す。 */
export async function inside(workdir: string, path: string): Promise<string> {
  const root = await Deno.realPath(workdir);
  const real = await realPath(resolve(root, path));
  const rel = relative(root, real);
  if (rel === ".." || rel.startsWith(".." + SEPARATOR) || isAbsolute(rel)) {
    throw new Error(`作業フォルダの外です: ${path}`);
  }
  return real;
}

/** まだないファイルは、親フォルダの実パスに名前を付けて返す。 */
async function realPath(path: string): Promise<string> {
  try {
    return await Deno.realPath(path);
  } catch (error) {
    if (!(error instanceof Deno.errors.NotFound)) throw error;
    if (await Deno.lstat(path).then(() => true, () => false)) {
      throw new Error(`リンク先がありません: ${path}`);
    }
    return join(await Deno.realPath(dirname(path)), basename(path));
  }
}

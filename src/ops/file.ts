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
import type { Op } from "./op.ts";

export const fileOps: Record<string, Op> = {
  "file.read": async ({ path, format }, { workdir }) => {
    const text = await Deno.readTextFile(await inside(workdir, String(path)));
    if (format === "json") return JSON.parse(text);
    if (format === "csv") return parse(text, { skipFirstRow: true });
    return text;
  },
  "file.write": async ({ path, content, append }, { workdir }) => {
    const target = await inside(workdir, String(path));
    const text = typeof content === "string"
      ? content
      : JSON.stringify(content);
    await Deno.writeTextFile(target, text, { append: append === true });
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

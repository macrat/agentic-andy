import {
  basename,
  dirname,
  isAbsolute,
  join,
  relative,
  resolve,
  SEPARATOR,
} from "@std/path";

/** 名前をパスの 1 階層としてだけ使えるようにする。区切りや `..` は拒む。 */
export function pathSegment(name: string): string {
  if (!/^[^/\\]+$/.test(name) || name === "." || name === "..") {
    throw new Error(`パスに使えない名前です: ${name}`);
  }
  return name;
}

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

/** フォルダにある `*.json` ファイルの、拡張子を除いた名前。 */
export async function jsonNames(folder: string): Promise<string[]> {
  return (await Array.fromAsync(Deno.readDir(folder)))
    .filter((e) => e.isFile && e.name.endsWith(".json"))
    .map((e) => e.name.slice(0, -".json".length))
    .sort();
}

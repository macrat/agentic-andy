/** 名前をパスの 1 階層としてだけ使えるようにする。区切りや `..` は拒む。 */
export function pathSegment(name: string): string {
  if (!/^[^/\\]+$/.test(name) || name === "." || name === "..") {
    throw new Error(`パスに使えない名前です: ${name}`);
  }
  return name;
}

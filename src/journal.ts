/**
 * 実行の記録。終わったステップの出力を持ち、再開時はそのステップを飛ばす。
 * 取り消せない操作を二重に行わないのも、この記録による。
 */
export type Journal = {
  get(key: string): Promise<{ output: unknown } | undefined>;
  put(key: string, output: unknown): Promise<void>;
};

/** 1 行に 1 ステップの JSON Lines ファイルに記録する。 */
export async function openJournal(path: string): Promise<Journal> {
  const entries = new Map<string, unknown>();
  try {
    for (const line of (await Deno.readTextFile(path)).split("\n")) {
      if (!line) continue;
      const { key, output } = JSON.parse(line);
      entries.set(key, output);
    }
  } catch (error) {
    if (!(error instanceof Deno.errors.NotFound)) throw error;
  }
  return {
    get: (key) =>
      Promise.resolve(
        entries.has(key) ? { output: entries.get(key) } : undefined,
      ),
    async put(key, output) {
      entries.set(key, output);
      const line = JSON.stringify({ key, output }) + "\n";
      await Deno.writeTextFile(path, line, { append: true });
    },
  };
}

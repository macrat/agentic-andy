// テストの前に、画面を埋め込んだ cmd/e2e のサーバーを作る(画面は先に npm run build で作っておく)。
import { execFileSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

export const root = resolve(dirname(fileURLToPath(import.meta.url)), "../..");
export const binary = resolve(root, "frontend/test-results/andy-e2e" + (process.platform === "win32" ? ".exe" : ""));

export default function build() {
  mkdirSync(dirname(binary), { recursive: true });
  const tags = process.platform === "linux" || process.platform === "darwin" ? "server,purego" : "server";
  execFileSync("go", ["build", "-tags", tags, "-o", binary, "./cmd/e2e"], { cwd: root, stdio: "inherit" });
}

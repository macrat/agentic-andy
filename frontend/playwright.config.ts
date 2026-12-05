import { defineConfig } from "@playwright/test";

// 画面だけを確かめる。Go の代わりに tests/mock.ts の実装を window.__andy に入れる。
export default defineConfig({
  testDir: "tests",
  timeout: 20_000,
  use: { baseURL: "http://127.0.0.1:4179", viewport: { width: 1280, height: 800 } },
  webServer: { command: "npx vite preview --port 4179 --strictPort --host 127.0.0.1", url: "http://127.0.0.1:4179", reuseExistingServer: false },
});

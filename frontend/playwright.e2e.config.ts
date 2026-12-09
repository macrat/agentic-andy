import { defineConfig } from "@playwright/test";

// 画面から本物の Go のバックエンドまで通す。テストごとに cmd/e2e のサーバーを起動する(e2e/fixture.ts)。
export default defineConfig({
  testDir: "e2e",
  timeout: 30_000,
  globalSetup: "./e2e/build.ts",
  use: { viewport: { width: 1280, height: 800 } },
});

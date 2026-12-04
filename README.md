# Agentic Andy

シナリオベースで日夜動き続けるエージェントシステムの試作。

## 開発

[Deno](https://deno.com/) と TypeScript、Playwright を使います。

```sh
deno fmt           # 整形
deno lint          # 静的解析
deno task browser  # Playwright の Chromium を入れる
deno task test     # テスト
deno task serve    # 常駐サーバーを起動する(API は src/http.ts)
```

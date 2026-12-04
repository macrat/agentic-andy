# Agentic Andy

シナリオベースで日夜動き続けるエージェントシステムの試作。

## 開発

[Deno](https://deno.com/) と TypeScript、Playwright を使います。

```sh
deno fmt           # 整形
deno lint          # 静的解析
deno task test     # テスト
deno compile -A -o dist/andy main.ts  # 単一の実行ファイルにする(--target で他の OS 向けにも作れる)
deno task serve    # 常駐サーバーを起動する(API は src/http.ts)
```

# Agentic Andy

シナリオベースで日夜動き続けるエージェントシステムの試作。

## 開発

Go で書いています。

```sh
gofmt -l .                 # 整形の漏れ
go vet ./...               # 静的解析
go test ./...              # テスト
go run ./cmd/andy serve    # 常駐サーバーを起動する(API は internal/api)
go run ./cmd/andy schema   # タスク(シナリオと起動のきっかけ)を書くための JSON Schema を出す
GOOS=windows go build -o dist/andy.exe ./cmd/andy  # 単一の実行ファイルにする
```

タスクの例は `examples/` にあります。

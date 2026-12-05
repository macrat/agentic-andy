# Agentic Andy

シナリオベースで日夜動き続けるエージェントシステムの試作。

## 開発

Go で書いています。

Linux では go コマンドに `-tags purego` を付けます(画面の GTK4 と WebKitGTK 6.0 を cgo なしで実行時に読み込む Wails の版を選ぶ)。

```sh
gofmt -l .                              # 整形の漏れ
go vet -tags purego ./...               # 静的解析
go test -tags purego ./...              # テスト(Linux の画面のテストは GTK4・WebKitGTK 6.0・Xvfb・dbus-daemon を使う)
go run -tags purego ./cmd/andy serve    # 画面なしで常駐する(API は internal/api、画面はブラウザで開く)
go run -tags purego ./cmd/andy schema   # タスク(シナリオと起動のきっかけ)を書くための JSON Schema を出す
```

トレイに常駐する単一の実行ファイルは、画面(frontend で `npm ci && npm run build`)を作ってから次のように作ります。

```sh
GOOS=windows CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui" -o dist/andy.exe ./cmd/andy
GOOS=linux CGO_ENABLED=0 go build -tags purego -trimpath -ldflags "-s -w" -o dist/andy ./cmd/andy
GOOS=darwin CGO_ENABLED=1 go build -trimpath -ldflags "-s -w" -o dist/andy ./cmd/andy   # macOS の上で
```

Linux の画面とトレイは、GTK4 と WebKitGTK 6.0(Debian/Ubuntu では libgtk-4-1 と libwebkitgtk-6.0-4)と、StatusNotifierItem のトレイ(KDE や GNOME の AppIndicator 拡張)を使います。ないときも `andy serve` は動きます。

失敗や承認待ちを知らせる OS の通知は、macOS ではアプリを .app に入れたときだけ出ます(通知に bundle identifier が要るため)。

タスクの例は `examples/` にあります。

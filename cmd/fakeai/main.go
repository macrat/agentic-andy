// fakeai は、結合テスト用のダミー LLM・Jev サーバーを立てる。
// OpenAI 互換と TypeSafe AI のクライアントのベース URL に http://<addr>/v1 を設定して使う。
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/macrat/agentic-andy/internal/fakeai"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8710", "待ち受けるアドレス")
	flag.Parse()
	log.Printf("http://%s/v1", *addr)
	log.Fatal(http.ListenAndServe(*addr, fakeai.AI{}.Handler()))
}

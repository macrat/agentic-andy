// fakeai は、手で試すためにダミーの OpenAI 互換サーバーと Jev サーバーを立てる。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/macrat/agentic-andy/internal/fakeai"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8089", "待ち受けるアドレス")
	flag.Parse()

	mux := http.NewServeMux()
	mux.Handle("/openai/", http.StripPrefix("/openai", fakeai.NewOpenAI()))
	mux.Handle("/jev/", http.StripPrefix("/jev", fakeai.NewJev()))

	fmt.Printf("OpenAI 互換: http://%s/openai/v1\n", *addr)
	fmt.Printf("Jev:         http://%s/jev/v1\n", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

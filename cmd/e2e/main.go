//go:build server

// e2e は、画面から本物の Go のバックエンドまで通す結合テスト(frontend/e2e)のためのサーバー。
// Wails のサーバーモード(-tags server)で画面を HTTP で出し、LLM と Jev はダミーのサーバー(fakeai)につなぐ。
// ダミーの答えは /control/push で積むか /control/answer で決め、受け取った要求は /control/requests で読む。起動したら、ダミーのサーバーの URL を 1 行目に出す。
//
//	go build -tags server,purego -o andy-e2e ./cmd/e2e
//	WAILS_SERVER_PORT=18080 ./andy-e2e -data DIR [-setup]
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/secret"
)

func main() {
	dataDir := flag.String("data", "", "データフォルダ")
	setup := flag.Bool("setup", false, "設定をせずに起動する(初回セットアップから始める)")
	flag.Parse()
	if err := run(*dataDir, *setup); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		os.Exit(1)
	}
}

func run(dataDir string, setup bool) error {
	lg := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	openai, jev := fakeai.NewOpenAI(), fakeai.NewJev()
	mux := http.NewServeMux()
	mux.Handle("/openai/", http.StripPrefix("/openai", openai))
	mux.Handle("/jev/", http.StripPrefix("/jev", jev))
	// 次に返す答えを積む。本文は fakeai.Reply の配列(ToolCalls の Args は JSON のオブジェクト)。
	mux.HandleFunc("POST /control/push", func(w http.ResponseWriter, r *http.Request) {
		var replies []fakeai.Reply
		if err := json.NewDecoder(r.Body).Decode(&replies); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, rep := range replies {
			openai.Push(rep)
		}
	})
	// モデル {model} への答えを決める(積んだ答えより優先する)。調査セッションのモデルは investigator。
	mux.HandleFunc("POST /control/answer/{model}", func(w http.ResponseWriter, r *http.Request) {
		var rep fakeai.Reply
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		openai.Answer(r.PathValue("model"), func(fakeai.Request) fakeai.Reply { return rep })
	})
	// 受け取った要求(LLM に渡った会話)を返す。
	mux.HandleFunc("GET /control/requests", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(openai.Requests()); err != nil {
			lg.Error("要求の記録を返せません", "err", err)
		}
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	go func() {
		if err := http.Serve(ln, mux); err != nil {
			lg.Error("ダミーのサーバーが止まりました", "err", err)
		}
	}()
	fake := "http://" + ln.Addr().String()
	fmt.Println(fake)

	a, err := app.Open(app.Options{DataDir: dataDir, Secrets: &secret.Memory{}, Log: lg})
	if err != nil {
		return err
	}
	if !setup {
		err := a.SaveSettings(&app.Settings{
			Connections: []engine.Connection{
				{Name: "fake", Provider: "openai-compatible", BaseURL: fake + "/openai/v1"},
				{Name: "typesafe", Provider: "typesafe", BaseURL: fake + "/jev/v1"},
			},
			Coordinator: "fake/model", Investigator: "fake/investigator", ArtifactDays: 365, RunDays: 30,
		})
		if err != nil {
			return errors.Join(err, a.Close())
		}
	}
	if err := a.Start(); err != nil {
		return errors.Join(err, a.Close())
	}
	var mu sync.Mutex
	var recorded []error
	closed, closeFailed, err := gui.Run(a, nil, gui.Exit{
		Close: a.Close,
		Record: func(err error) error {
			mu.Lock()
			defer mu.Unlock()
			recorded = append(recorded, err)
			return nil
		},
		Pending: func(error) func() { return func() {} },
	}, lg)
	if !closed {
		err = errors.Join(err, errors.New("データフォルダを閉じ終わりません"))
	}
	if closeFailed {
		err = errors.Join(err, errors.New("データフォルダを正しく閉じられません"))
	}
	mu.Lock()
	defer mu.Unlock()
	return errors.Join(append(recorded, err)...)
}

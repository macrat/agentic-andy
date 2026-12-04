// andy は Agentic Andy の実行ファイル。
//
//	andy serve [-addr 127.0.0.1:7391] [-data フォルダ]   常駐して、手元からだけ使える HTTP API を開く
//	andy schema                                         シナリオを書くための JSON Schema を出す
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"

	"github.com/macrat/agentic-andy/internal/api"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "andy:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "schema":
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(scenario.Schema(ops.Catalog))
	}
	return usage()
}

func usage() error {
	return errors.New("使い方: andy serve [-addr 127.0.0.1:7391] [-data フォルダ] | andy schema")
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7391", "待ち受けるアドレス。手元のアドレスだけ")
	dir := fs.String("data", defaultDataDir(), "データを置くフォルダ")
	if err := fs.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("手元のアドレスでだけ待ち受けます: %s", *addr)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	svc, err := service.Open(service.Options{Dir: *dir, Secrets: secrets.Keyring{}, Families: ops.Families, Logger: log})
	if err != nil {
		return err
	}
	defer svc.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	srv := &http.Server{Addr: *addr, Handler: api.New(svc, log), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("待ち受けています", "addr", *addr, "data", *dir)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// defaultDataDir は OS ごとのアプリのデータの置き場所。
func defaultDataDir() string {
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "AgenticAndy")
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Application Support", "AgenticAndy")
		}
	default:
		if d := os.Getenv("XDG_DATA_HOME"); d != "" {
			return filepath.Join(d, "agentic-andy")
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".local", "share", "agentic-andy")
		}
	}
	return "andy-data"
}

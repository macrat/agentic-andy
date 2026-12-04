// andy は Agentic Andy の実行ファイル。
//
//	andy [-addr 127.0.0.1:7391] [-data フォルダ]         システムトレイに常駐して、画面の窓を出す
//	andy serve [-addr 127.0.0.1:7391] [-data フォルダ]   画面なしで常駐する。画面はブラウザで開く
//	andy schema                                         タスクを書くための JSON Schema を出す
//
// どちらの常駐でも、手元からだけ使える HTTP で画面と API(/api)を出す。
package main

//go:generate go run ./winres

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
	"strings"
	"time"

	"github.com/macrat/agentic-andy/frontend"
	"github.com/macrat/agentic-andy/internal/api"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
	"github.com/macrat/agentic-andy/internal/web"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		reportError("andy: " + err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return desktop(args)
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "schema":
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(scenario.Schema(ops.Catalog))
	}
	return errors.New("使い方: andy [-addr 127.0.0.1:7391] [-data フォルダ] | andy serve [-addr 127.0.0.1:7391] [-data フォルダ] | andy schema")
}

// server は常駐中のサービスと、それを出す HTTP サーバー。
type server struct {
	svc     *service.Service
	srv     *http.Server
	handler http.Handler
	addr    string
	errc    chan error
}

// start はフラグを読み、サービスを開いて HTTP で待ち受け始める。待ち受けられなければエラーを返す。
func start(name string, args []string, log *slog.Logger) (*server, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:7391", "待ち受けるアドレス。手元のアドレスだけ")
	dir := fs.String("data", defaultDataDir(), "データを置くフォルダ")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return nil, err
	}
	if !api.IsLocalHost(host) {
		return nil, fmt.Errorf("手元のアドレスでだけ待ち受けます: %s", *addr)
	}
	svc, err := service.Open(service.Options{Dir: *dir, Secrets: secrets.Keyring{}, Catalog: ops.Catalog, Logger: log})
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		svc.Close()
		return nil, err
	}
	s := &server{svc: svc, handler: web.Handler(api.New(svc, log), frontend.Files), addr: l.Addr().String(), errc: make(chan error, 1)}
	s.srv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { s.errc <- s.srv.Serve(l) }()
	log.Info("待ち受けています", "addr", "http://"+s.addr, "data", *dir)
	return s, nil
}

func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(s.srv.Shutdown(ctx), s.svc.Close())
}

func serve(args []string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	s, err := start("serve", args, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	select {
	case err := <-s.errc:
		return errors.Join(err, s.close())
	case <-ctx.Done():
		return s.close()
	}
}

func desktop(args []string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var s *server
	err := gui.Run(log, func() (http.Handler, error) {
		var err error
		s, err = start("andy", args, log)
		if err != nil {
			return nil, err
		}
		return s.handler, nil
	})
	if s != nil {
		err = errors.Join(err, s.close())
	}
	return err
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

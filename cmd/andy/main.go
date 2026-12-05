// andy は Agentic Andy の実行ファイル。
//
//	andy [-addr 127.0.0.1:7391] [-data フォルダ]         システムトレイに常駐して、画面の窓を出す
//	andy serve [-addr 127.0.0.1:7391] [-data フォルダ]   画面なしで常駐する。画面はブラウザで開く
//	andy schema                                         タスクを書くための JSON Schema を出す
//
// どちらの常駐でも、手元からだけ使える HTTP で画面と API(/api)を出す。
package main

//go:generate go tool go-winres make --in winres/winres.json --arch amd64,arm64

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
	"github.com/macrat/agentic-andy/internal/coordinator"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/ops"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		reportError("andy: " + err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return desktop(args, log)
	}
	switch args[0] {
	case "serve":
		return serve(args[1:], log)
	case "schema":
		e := json.NewEncoder(os.Stdout)
		e.SetIndent("", "  ")
		return e.Encode(scenario.Schema(ops.Catalog))
	}
	return errors.New("使い方: andy [-addr 127.0.0.1:7391] [-data フォルダ] | andy serve [-addr 127.0.0.1:7391] [-data フォルダ] | andy schema")
}

// server は常駐中のサービスと、画面と API を出す HTTP サーバー。
type server struct {
	svc *service.Service
	srv *http.Server
	// url は画面を開く URL。
	url string
	// errc は HTTP サーバーが止まった理由を受け取る。
	errc chan error
}

// start はフラグを読み、HTTP で待ち受けてサービスを開く。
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
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		return nil, err
	}
	keyring := secrets.Keyring{}
	svc, err := service.Open(service.Options{Dir: *dir, Secrets: keyring, Catalog: ops.Catalog, Logger: log})
	if err != nil {
		l.Close()
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", api.New(svc, coordinator.New(svc, keyring), log))
	mux.Handle("/", http.FileServerFS(frontend.Files))
	s := &server{
		svc:  svc,
		srv:  &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second},
		url:  "http://" + l.Addr().String() + "/",
		errc: make(chan error, 1),
	}
	go func() { s.errc <- s.srv.Serve(l) }()
	log.Info("待ち受けています", "url", s.url, "data", *dir)
	return s, nil
}

func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(s.srv.Shutdown(ctx), s.svc.Close())
}

func serve(args []string, log *slog.Logger) error {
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

func desktop(args []string, log *slog.Logger) error {
	app, err := gui.New(log)
	if err != nil {
		return err
	}
	s, err := start("andy", args, log)
	if err != nil {
		return err
	}
	// HTTP サーバーが止まったら、窓だけ残さずアプリも止める
	stopped := make(chan error, 1)
	go func() {
		err := <-s.errc
		if !errors.Is(err, http.ErrServerClosed) {
			app.Quit()
		}
		stopped <- err
	}()
	err = app.Run(s.url)
	err = errors.Join(err, s.close())
	if serveErr := <-stopped; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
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

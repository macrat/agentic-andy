// andy は Agentic Andy の実行ファイル。
//
//	andy [-addr 127.0.0.1:7391] [-data フォルダ]         システムトレイに常駐して、画面の窓を出す
//	andy serve [-addr 127.0.0.1:7391] [-data フォルダ]   画面なしで常駐する。画面はブラウザで開く
//	andy schema                                         タスクを書くための JSON Schema を出す
//
// どちらの常駐でも、手元からだけ使える HTTP で画面と API(/api)を出す。
// ログは標準エラーと、データのフォルダの logs/andy.log に出す。
package main

//go:generate go tool go-winres make --in winres/winres.json --arch amd64,arm64

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/macrat/agentic-andy/frontend"
	"github.com/macrat/agentic-andy/internal/api"
	"github.com/macrat/agentic-andy/internal/coordinator"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/investigate"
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

// server は常駐中のサービスと、画面と API を出す HTTP サーバー。
type server struct {
	svc *service.Service
	srv *http.Server
	// url は画面を開く URL。
	url string
	// errc は HTTP サーバーが止まった理由を受け取る。
	errc chan error
}

// config は常駐のフラグ。
type config struct {
	addr string
	dir  string
}

// boot はフラグを読み、ログを開く。ログは終わるときに閉じる。
func boot(name string, args []string) (config, *slog.Logger, io.Closer, error) {
	var c config
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&c.addr, "addr", "127.0.0.1:7391", "待ち受けるアドレス。手元のアドレスだけ")
	fs.StringVar(&c.dir, "data", defaultDataDir(), "データを置くフォルダ")
	if err := fs.Parse(args); err != nil {
		return c, nil, nil, err
	}
	log, file, err := openLog(c.dir)
	return c, log, file, err
}

// openLog は、標準エラーと、データのフォルダの logs/andy.log に出すログを作る。
// トレイに常駐する Windows の画面のアプリには標準エラーがないので、ファイルにも残す。ファイルは大きくなると切り替え、古いものは消す。
func openLog(dir string) (*slog.Logger, io.Closer, error) {
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		return nil, nil, err
	}
	file := &lumberjack.Logger{
		Filename:   filepath.Join(logs, "andy.log"),
		MaxSize:    10, // MB
		MaxBackups: 5,
		MaxAge:     30, // 日
	}
	return slog.New(slog.NewMultiHandler(slog.NewTextHandler(file, nil), slog.NewTextHandler(os.Stderr, nil))), file, nil
}

// start は HTTP で待ち受けてサービスを開く。
// notify が nil でなければ、利用者に知らせたいことをそれで知らせる。
func start(c config, log *slog.Logger, notify func(service.Notice)) (*server, error) {
	host, _, err := net.SplitHostPort(c.addr)
	if err != nil {
		return nil, err
	}
	if !api.IsLocalHost(host) {
		return nil, fmt.Errorf("手元のアドレスでだけ待ち受けます: %s", c.addr)
	}
	l, err := net.Listen("tcp", c.addr)
	if err != nil {
		return nil, err
	}
	keyring := secrets.Keyring{}
	svc, err := service.Open(service.Options{Dir: c.dir, Secrets: keyring, Families: ops.Families, Logger: log,
		Investigate: investigate.Investigator{Secrets: keyring}.Run,
		Announce:    coordinator.Announcement,
		Report:      coordinator.Report,
		Notify:      notify,
	})
	if err != nil {
		l.Close()
		return nil, err
	}
	coord := coordinator.New(svc, keyring)
	mux := http.NewServeMux()
	mux.Handle("/api/", api.New(svc, coord, log))
	mux.Handle("/", http.FileServerFS(frontend.Files))
	// 止めるときは、経過を流し続ける応答のような終わらないリクエストも打ち切る
	ctx, cancel := context.WithCancel(context.Background())
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	srv.RegisterOnShutdown(cancel)
	s := &server{
		svc:  svc,
		srv:  srv,
		url:  "http://" + l.Addr().String() + "/",
		errc: make(chan error, 1),
	}
	go func() { s.errc <- s.srv.Serve(l) }()
	log.Info("待ち受けています", "url", s.url, "data", c.dir)
	return s, nil
}

func (s *server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(s.srv.Shutdown(ctx), s.svc.Close())
}

func serve(args []string) error {
	c, log, file, err := boot("serve", args)
	if err != nil {
		return err
	}
	defer file.Close()
	s, err := start(c, log, nil)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	select {
	case err := <-s.errc:
		return errors.Join(err, s.close())
	case <-ctx.Done():
		return s.close()
	}
}

func desktop(args []string) error {
	c, log, file, err := boot("andy", args)
	if err != nil {
		return err
	}
	defer file.Close()
	app, err := gui.New(log)
	if err != nil {
		return err
	}
	s, err := start(c, log, func(n service.Notice) { app.Notify(notice(n)) })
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
	err = app.Run(s.url, s.svc)
	err = errors.Join(err, s.close())
	if serveErr := <-stopped; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

// notice は、利用者に知らせたいことを OS の通知にする。押すと、承認待ちならタスクの画面を、失敗ならチャットのそのカードを開く。
func notice(n service.Notice) gui.Notice {
	switch n.Kind {
	case service.NoticeFailed:
		return gui.Notice{ID: "run-" + n.Run, Title: "タスク " + n.Task + " が失敗しました", Body: n.Message, Path: "/chat/run/" + url.PathEscape(n.Run)}
	default:
		return gui.Notice{ID: "task-" + n.Task, Title: "タスク " + n.Task + " が承認を待っています", Body: "内容を確かめて承認してください。", Path: "/tasks/" + url.PathEscape(n.Task)}
	}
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

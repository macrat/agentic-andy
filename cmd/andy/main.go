//go:generate go tool go-winres make --in winres/winres.json --arch amd64,arm64

// andy は Agentic Andy。引数なしで起動すると画面(GUI)で動き、CLI のコマンドを渡すと CLI で動く。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/macrat/agentic-andy/internal/cli"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/instance"
)

func main() {
	if isCLI(os.Args[1:]) {
		attachConsole()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		code := cli.Run(ctx, os.Args[1:], cli.StdIO())
		stop()
		os.Exit(code)
	}
	fs := flag.NewFlagSet("andy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dataDir := fs.String("data", "", "")
	if err := fs.Parse(os.Args[1:]); err != nil {
		gui.ShowError("引数を読めません: " + err.Error())
		os.Exit(2)
	}
	lg := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	inst, err := instance.Open(*dataDir, lg)
	if err != nil {
		gui.ShowError(err.Error())
		os.Exit(1)
	}
	if err := inst.App.Start(); err != nil {
		gui.ShowError(errors.Join(err, inst.Close()).Error())
		os.Exit(1)
	}
	inst.AlertExitErrors()
	// 画面の「終了」で閉じる(閉じられなければ画面がダイアログで知らせる)。OS のログアウトなどで終わったときは、ここで閉じる。
	closeOnce := sync.OnceValue(inst.App.Close)
	var closedByGUI atomic.Bool
	err = gui.Run(inst.App, func() error { closedByGUI.Store(true); return closeOnce() }, lg)
	cerr := closeOnce()
	report := err // 画面の「終了」で閉じられなかったときは、画面がもうダイアログで知らせている
	if cerr != nil && !closedByGUI.Load() {
		report = errors.Join(report, fmt.Errorf("データフォルダを正しく閉じられません: %w", cerr))
	}
	deliver := func(err error) {
		if !gui.ShowError(err.Error()) {
			// 画面がもうないので、次に起動したときに知らせる。
			if rerr := inst.RecordExitError(err); rerr != nil {
				fmt.Fprintln(os.Stderr, "andy: 終了のときのエラーを残せません:", rerr)
			}
		}
	}
	if report != nil {
		deliver(report)
	}
	// エラーを残し終えてからロックを外す(すぐ次に起動したものが、残している途中のファイルを読んで消さないように)。
	// 外せなければロックはまだあるので、そのエラーも残せる。
	if uerr := inst.Unlock(); uerr != nil {
		cerr = errors.Join(cerr, uerr)
		deliver(fmt.Errorf("データフォルダのロックを外せません: %w", uerr))
	}
	if err != nil || cerr != nil {
		os.Exit(1)
	}
}

// isCLI は、引数に CLI のコマンドがあるか(-data の値は飛ばす)。
func isCLI(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-data" || a == "--data" {
			i++
			continue
		}
		if len(a) > 0 && a[0] == '-' {
			if a == "-h" || a == "-help" || a == "--help" {
				return true
			}
			continue
		}
		return slices.Contains(cli.Commands, a)
	}
	return false
}

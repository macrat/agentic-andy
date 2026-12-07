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
	"strings"
	"sync"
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
	if err := fs.Parse(withoutActivation(os.Args[1:])); err != nil {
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
	// 次に起動したときに知らせるよう、エラーを残す。
	record := func(err error) {
		if rerr := inst.RecordExitError(err); rerr != nil {
			fmt.Fprintln(os.Stderr, "andy: 終了のときのエラーを残せません:", rerr)
		}
	}
	// 画面が終わる前に閉じる(閉じられなければ画面がダイアログで知らせる。macOS で OS から求められて終わるときは、
	// Run から戻らないので record に渡す)。戻ったら、閉じ終えるまで待って結果を知らせる。
	closeOnce := sync.OnceValue(inst.App.Close)
	shown, err := gui.Run(inst.App, closeOnce, func(err error) {
		record(fmt.Errorf("データフォルダを正しく閉じられません: %w", err))
	}, lg)
	cerr := closeOnce()
	report := err
	if cerr != nil && !shown {
		report = errors.Join(report, fmt.Errorf("データフォルダを正しく閉じられません: %w", cerr))
	}
	deliver := func(err error) {
		if !gui.ShowError(err.Error()) {
			record(err) // 画面がもうないので、次に起動したときに知らせる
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

// withoutActivation は、Windows が OS の通知を押されて起動するときに付ける引数(-Embedding)を除く。
func withoutActivation(args []string) []string {
	return slices.DeleteFunc(slices.Clone(args), func(a string) bool {
		return strings.EqualFold(a, "-Embedding") || strings.EqualFold(a, "/Embedding")
	})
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

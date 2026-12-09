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
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/macrat/agentic-andy/internal/cli"
	"github.com/macrat/agentic-andy/internal/gui"
	"github.com/macrat/agentic-andy/internal/instance"
)

func main() {
	if isCLI(os.Args[1:]) {
		attachConsole()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		// 止めている途中で止まらなくても、2 度目のシグナルではすぐ終われるよう、1 度目のあとは受けない。
		context.AfterFunc(ctx, stop)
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
	record := func(err error) error {
		rerr := inst.RecordExitError(err)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "andy: 終了のときのエラーを残せません:", rerr)
		}
		return rerr
	}
	pending := func(err error) func() {
		clear, rerr := inst.RecordPendingExitError(err)
		if rerr != nil {
			fmt.Fprintln(os.Stderr, "andy: 終了のときのエラーを残せません:", rerr)
			return nil
		}
		return func() {
			if err := clear(); err != nil {
				fmt.Fprintln(os.Stderr, "andy: 終了のときの仮の記録を消せません:", err)
			}
		}
	}
	// 画面が、終わる前にデータフォルダを閉じ、閉じた結果を知らせる。
	// OS の通知を押して起動し直すときも、同じデータフォルダを開く。
	relaunch := []string{"-data", inst.Dir}
	if abs, err := filepath.Abs(inst.Dir); err == nil {
		relaunch[1] = abs
	}
	closed, closeFailed, err := gui.Run(inst.App, relaunch, gui.Exit{Close: inst.App.Close, Record: record, Pending: pending}, lg)
	deliver := func(err error) {
		if !gui.ShowError(err.Error()) {
			record(err) // ダイアログを出せないので、次に起動したときに知らせる
		}
	}
	if err != nil {
		deliver(err)
	}
	if !closed {
		// 閉じ終わらないので、ロックを外さずに終わる(閉じている途中のものを次に起動したものに開かせない。
		// ロックはプロセスが終わると外れ、仮に残した記録を次の起動で知らせる)。
		os.Exit(1)
	}
	// エラーを残し終えてからロックを外す(すぐ次に起動したものが、残している途中のファイルを読んで消さないように)。
	// 外せなければロックはまだあるので、そのエラーも残せる。
	if uerr := inst.Unlock(); uerr != nil {
		err = errors.Join(err, uerr)
		deliver(fmt.Errorf("データフォルダのロックを外せません: %w", uerr))
	}
	if err != nil || closeFailed {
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

// Package cli はヘッドレスのサーバー向けの CLI。できるのは、シナリオの静的チェック、シナリオの実行、
// タスクの管理、秘密情報の管理、serve(スケジュールに沿った実行と MCP サーバー)だけ。
package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"unicode"

	"golang.org/x/term"

	"github.com/macrat/agentic-andy/internal/app"
	"github.com/macrat/agentic-andy/internal/instance"
	"github.com/macrat/agentic-andy/internal/store"
)

// Commands は CLI のコマンドの名前。これ以外の引数で起動したときは GUI で動く。
var Commands = []string{"check", "run", "task", "secret", "serve", "help"}

// IO は CLI の入出力。
type IO struct {
	In       io.Reader
	Out, Err io.Writer
	// ReadSecret は、端末から秘密情報の値を表示せずに読む。nil なら In から 1 行読む。
	ReadSecret func(ctx context.Context) (string, error)
}

// StdIO は標準入出力。
func StdIO() IO {
	std := IO{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		std.ReadSecret = func(ctx context.Context) (string, error) {
			// 表示を戻すまでは Ctrl+C で終わらせない(2 度目の Ctrl+C で、表示を止めたまま端末を残さない)。
			// 1 度目の Ctrl+C は、呼んだ側が ctx を終わらせる。
			sig := make(chan os.Signal, 1)
			signal.Notify(sig, os.Interrupt)
			defer signal.Stop(sig)
			// 読み始める前に表示を止めておく(止めた途中で戻しても、あとから止め直されない)。
			restore, err := noEcho(fd)
			if err != nil {
				return "", err
			}
			defer restore()
			fmt.Fprint(os.Stderr, "値: ")
			defer fmt.Fprintln(os.Stderr)
			v, err := readLine(ctx, os.Stdin)
			if errors.Is(err, io.EOF) {
				err = errCanceled // 端末では、何も入れずに入力を終えるのは止めたとき(Ctrl+D、Windows の Ctrl+C)
			} else if err == nil && strings.ContainsFunc(v, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
				err = errors.New("値に制御文字(矢印キーや Ctrl を押した文字など)が入っています。もう一度コマンドを実行して入れ直してください")
			}
			return v, err
		}
	}
	return std
}

// errCanceled は、入力の途中で止められたこと。
var errCanceled = errors.New("中止しました")

// readCtx は read の結果を待つ。ctx が終われば待たずに戻る(端末からの読み込みは止められないので、残して戻る)。
func readCtx(ctx context.Context, read func() (string, error)) (string, error) {
	type result struct {
		v   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := read()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if ctx.Err() != nil { // Ctrl+C で読み込みも終わった(Windows)
			return "", errCanceled
		}
		return r.v, r.err
	case <-ctx.Done():
		return "", errCanceled
	}
}

// readLine は 1 行読む(改行は除く)。ctx が終われば待たずに戻る。何も読まずに入力が終われば io.EOF を返す。
func readLine(ctx context.Context, r io.Reader) (string, error) {
	return readCtx(ctx, func() (string, error) {
		line, err := bufio.NewReader(r).ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" {
			return "", io.EOF // 何も入れずに入力が終わった(Ctrl+D や空の標準入力)
		} else if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	})
}

const usage = `使い方: andy [-data フォルダ] <コマンド> [引数]

  check <ファイル>                  シナリオかタスクのファイルを静的チェックする(画面の起動中も使える)
  run <ファイル>                    シナリオを 1 回実行し、出力を表示する
  task list                         タスクの一覧
  task get <ID>                     タスクの詳細
  task add [-y] <ファイル>          タスクを追加する(読むもの・送るものを示して確認する。-y で省く)
  task update [-y] <ID> <ファイル>  タスクを変更する
  task delete <ID>                  タスクを削除する
  task enable <ID> / disable <ID>   タスクを有効・無効にする
  task runs [<ID>]                  実行記録の一覧
  task log <実行ID>                 実行ログ
  secret list                       秘密情報の一覧(オリジンと名前だけ)
  secret add <オリジン> <名前>      秘密情報を追加する(値は標準入力から読む)
  secret update <オリジン> <名前>   秘密情報の値を変える
  secret delete <オリジン> <名前>   秘密情報を削除する
  serve                             タスクをスケジュールに沿って実行し、標準入出力で MCP サーバーとして動く

タスクのファイルは {"title", "description", "scenario", "triggers", "browserVisible"} の JSON
(画面でエクスポートしたファイルも使える)。
`

// Run は CLI を実行し、終了コードを返す。
func Run(ctx context.Context, args []string, io IO) int {
	fs := flag.NewFlagSet("andy", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	dataDir := fs.String("data", "", "データフォルダ")
	fs.Usage = func() {}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(io.Out, usage)
			return 0
		}
		fmt.Fprint(io.Err, usage)
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" {
		fmt.Fprint(io.Out, usage)
		return 0
	}
	if err := run(ctx, *dataDir, rest, io); err != nil {
		var pe *app.ProblemsError
		if errors.As(err, &pe) {
			printJSON(io.Out, pe.Report)
		}
		fmt.Fprintln(io.Err, "andy:", err)
		var ue usageError
		if errors.As(err, &ue) {
			return 2
		}
		return 1
	}
	return 0
}

type usageError string

func (e usageError) Error() string { return string(e) + "(andy help で使い方を表示)" }

func run(ctx context.Context, dataDir string, args []string, io IO) (err error) {
	cmd, args := args[0], args[1:]
	switch cmd {
	case "check":
		return check(args, io) // データフォルダを開かない(画面が起動していても使える)
	case "run", "task", "secret", "serve":
	default:
		return usageError("コマンド " + cmd + " はありません")
	}
	inst, err := instance.Open(dataDir, slog.New(slog.NewTextHandler(io.Err, nil)))
	if err != nil {
		return err
	}
	a := inst.App
	defer func() {
		if cerr := inst.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("データフォルダを正しく閉じられません: %w", cerr))
		}
	}()
	c := &cmdCtx{ctx: ctx, a: a, io: io}
	switch cmd {
	case "run":
		return c.run(args)
	case "task":
		return c.task(args)
	case "secret":
		return c.secret(args)
	default:
		if len(args) != 0 {
			return usageError("serve は引数を取りません")
		}
		return serve(ctx, a, io)
	}
}

type cmdCtx struct {
	ctx context.Context
	a   *app.App
	io  IO
}

func printJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintln(w, string(b))
}

func need(args []string, n int, what string) error {
	if len(args) != n {
		return usageError(what)
	}
	return nil
}

var errNoTitle = errors.New("タスクのファイルには title と scenario を書いてください(description・triggers・browserVisible は省けます)")

// readTaskFile はタスクのファイルを読む。シナリオだけのファイルなら起動のきっかけのないタスクとして読む。
func readTaskFile(path string) (app.TaskSpec, bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return app.TaskSpec{}, false, err
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(b, &probe); err != nil {
		return app.TaskSpec{}, false, fmt.Errorf("%s を JSON として読めません: %w", path, err)
	}
	if _, ok := probe["scenario"]; !ok {
		return app.TaskSpec{Scenario: b}, false, nil
	}
	var f app.TaskFile
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields() // 書き間違えた項目(起動のきっかけなど)を黙って捨てない
	if err := d.Decode(&f); err != nil {
		return f.TaskSpec, true, fmt.Errorf("%s をタスクとして読めません: %w", path, err)
	}
	if f.Format != "" && f.Format != app.TaskFileFormat {
		return f.TaskSpec, true, fmt.Errorf("%s は Agentic Andy のタスクのファイルではありません(format が %q)", path, f.Format)
	}
	return f.TaskSpec, true, nil
}

func check(args []string, io IO) error {
	if err := need(args, 1, "check にはファイルを 1 つ渡してください"); err != nil {
		return err
	}
	spec, isTask, err := readTaskFile(args[0])
	if err != nil {
		return err
	}
	if isTask && strings.TrimSpace(spec.Title) == "" {
		return errNoTitle
	}
	_, rep := app.Check(app.Catalog(), spec.Scenario, spec.Triggers)
	if !rep.OK() {
		return &app.ProblemsError{Report: rep}
	}
	printJSON(io.Out, rep)
	return nil
}

func (c *cmdCtx) run(args []string) error {
	if err := need(args, 1, "run にはシナリオのファイルを 1 つ渡してください"); err != nil {
		return err
	}
	spec, isTask, err := readTaskFile(args[0])
	if isTask {
		// 起動のきっかけやブラウザの画面の設定は、単発の実行では使えないので、タスクとして登録して実行する。
		msg := "run にはシナリオのファイルを渡してください(タスクのファイルは task add で登録します)"
		if err != nil {
			msg += "。" + err.Error()
		}
		return usageError(msg)
	}
	if err != nil {
		return err
	}
	r, err := c.a.RunScenario(c.ctx, spec.Scenario)
	if err != nil {
		return err
	}
	if r.Status != store.RunSucceeded {
		return fmt.Errorf("実行が止まりました(ステップ %s): %s(実行 ID %s)", r.ErrorStep, r.Error, r.ID)
	}
	fmt.Fprintln(c.io.Out, string(r.Output))
	return nil
}

func (c *cmdCtx) task(args []string) error {
	if len(args) == 0 {
		return usageError("task のあとに list・get・add・update・delete・enable・disable・runs・log のどれかを書いてください")
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "list":
		vs, err := c.a.TaskRows()
		if err != nil {
			return err
		}
		printJSON(c.io.Out, vs)
	case "get":
		if err := need(args, 1, "task get には ID を渡してください"); err != nil {
			return err
		}
		v, err := c.a.TaskView(args[0])
		if err != nil {
			return err
		}
		printJSON(c.io.Out, v)
	case "add", "update":
		return c.save(sub, args)
	case "delete":
		if err := need(args, 1, "task delete には ID を渡してください"); err != nil {
			return err
		}
		_, err := c.a.DeleteTask(app.AuthorHuman, args[0])
		return err
	case "enable", "disable":
		if err := need(args, 1, "task "+sub+" には ID を渡してください"); err != nil {
			return err
		}
		_, err := c.a.SetEnabled(app.AuthorHuman, args[0], sub == "enable")
		return err
	case "runs":
		if len(args) > 1 {
			return usageError("task runs にはタスクの ID を 1 つだけ渡せます")
		}
		id := ""
		if len(args) == 1 {
			id = args[0]
		}
		runs, err := c.a.Runs(id, 100)
		if err != nil {
			return err
		}
		printJSON(c.io.Out, runs)
	case "log":
		if err := need(args, 1, "task log には実行の ID を渡してください"); err != nil {
			return err
		}
		v, err := c.a.RunView(args[0])
		if err != nil {
			return err
		}
		printJSON(c.io.Out, v)
	default:
		return usageError("task " + sub + " はありません")
	}
	return nil
}

func (c *cmdCtx) save(sub string, args []string) error {
	fs := flag.NewFlagSet("task "+sub, flag.ContinueOnError)
	fs.SetOutput(c.io.Err)
	yes := fs.Bool("y", false, "確認を省く")
	if err := fs.Parse(args); err != nil {
		return usageError("引数を読めません")
	}
	args = fs.Args()
	id := ""
	if sub == "update" {
		if err := need(args, 2, "task update には ID とファイルを渡してください"); err != nil {
			return err
		}
		id, args = args[0], args[1:]
	} else if err := need(args, 1, "task add にはファイルを渡してください"); err != nil {
		return err
	}
	spec, isTask, err := readTaskFile(args[0])
	if err != nil {
		return err
	}
	if !isTask || strings.TrimSpace(spec.Title) == "" {
		return errNoTitle
	}
	_, rep := c.a.Check(spec.Scenario, spec.Triggers)
	if !rep.OK() {
		return &app.ProblemsError{Report: rep}
	}
	if !*yes {
		fmt.Fprintf(c.io.Err, "タスク「%s」\n%s", spec.Title, app.DescribeReport(rep, spec.Triggers))
		fmt.Fprint(c.io.Err, "この内容で保存しますか? [y/N] ")
		line, err := readLine(c.ctx, c.io.In)
		if errors.Is(err, errCanceled) {
			return err
		} else if errors.Is(err, io.EOF) {
			line = "" // 答えがなければ保存しない
		} else if err != nil {
			return fmt.Errorf("答えを読めません: %w", err)
		}
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("キャンセルしました")
		}
	}
	res, err := c.a.SaveTask(app.AuthorHuman, id, spec)
	if err != nil {
		return err
	}
	printJSON(c.io.Out, res.Task)
	return nil
}

func (c *cmdCtx) secret(args []string) error {
	if len(args) == 0 {
		return usageError("secret のあとに list・add・update・delete のどれかを書いてください")
	}
	sub, args := args[0], args[1:]
	if sub == "list" {
		s, err := c.a.Secrets()
		if err != nil {
			return err
		}
		printJSON(c.io.Out, s)
		return nil
	}
	if sub != "add" && sub != "update" && sub != "delete" {
		return usageError("secret " + sub + " はありません")
	}
	if err := need(args, 2, "secret "+sub+" にはオリジンと名前を渡してください"); err != nil {
		return err
	}
	origin, name := args[0], args[1]
	exists, err := c.a.HasSecret(origin, name)
	if err != nil {
		return err
	}
	switch sub {
	case "add", "update":
		if sub == "add" && exists {
			return errors.New("その秘密情報はすでにあります。値を変えるときは secret update を使ってください")
		}
		if sub == "update" && !exists {
			return errors.New("その秘密情報はありません")
		}
		v, err := c.readSecret()
		if err != nil {
			return err
		}
		return c.a.SetSecret(origin, name, v)
	default: // delete
		return c.a.DeleteSecret(origin, name)
	}
}

// readSecret は秘密情報の値を読む。値はコマンドの引数に載せない(ほかのプロセスから見えるため)。
func (c *cmdCtx) readSecret() (string, error) {
	read := func() (string, error) { return readLine(c.ctx, c.io.In) }
	if c.io.ReadSecret != nil {
		read = func() (string, error) { return c.io.ReadSecret(c.ctx) }
	}
	v, err := read()
	if errors.Is(err, io.EOF) {
		return "", errors.New("値を読めません(入力がありません)")
	}
	return v, err
}

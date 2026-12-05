// Package cli はヘッドレスのサーバー向けの CLI。できるのは、シナリオの静的チェック、シナリオの実行、
// タスクの管理、秘密情報の管理、serve(スケジュールに沿った実行と MCP サーバー)だけ。
package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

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
	ReadSecret func() (string, error)
}

// StdIO は標準入出力。
func StdIO() IO {
	io := IO{In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
	if term.IsTerminal(int(os.Stdin.Fd())) {
		io.ReadSecret = func() (string, error) {
			fmt.Fprint(os.Stderr, "値: ")
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			return string(b), err
		}
	}
	return io
}

const usage = `使い方: andy [-data フォルダ] <コマンド> [引数]

  check <ファイル>                  シナリオかタスクのファイルを静的チェックする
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

タスクのファイルは {"title", "description", "scenario", "triggers", "browserVisible"} の JSON。
`

// Run は CLI を実行し、終了コードを返す。
func Run(ctx context.Context, args []string, io IO) int {
	fs := flag.NewFlagSet("andy", flag.ContinueOnError)
	fs.SetOutput(io.Err)
	dataDir := fs.String("data", "", "データフォルダ")
	fs.Usage = func() { fmt.Fprint(io.Err, usage) }
	if err := fs.Parse(args); err != nil {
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

// Open はデータフォルダをロックして開く。
func Open(dataDir string, lg *slog.Logger) (*app.App, func(), error) {
	if dataDir == "" {
		d, err := instance.DefaultDataDir()
		if err != nil {
			return nil, nil, err
		}
		dataDir = d
	}
	unlock, err := instance.Lock(dataDir)
	if err != nil {
		return nil, nil, err
	}
	a, err := app.Open(app.Options{DataDir: dataDir, Log: lg})
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return a, func() { a.Close(); unlock() }, nil
}

func run(ctx context.Context, dataDir string, args []string, io IO) error {
	cmd, args := args[0], args[1:]
	switch cmd {
	case "check", "run", "task", "secret", "serve":
	default:
		return usageError("コマンド " + cmd + " はありません")
	}
	a, closeApp, err := Open(dataDir, slog.New(slog.NewTextHandler(io.Err, nil)))
	if err != nil {
		return err
	}
	defer closeApp()
	c := &cmdCtx{ctx: ctx, a: a, io: io}
	switch cmd {
	case "check":
		return c.check(args)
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
	var spec app.TaskSpec
	if err := json.Unmarshal(b, &spec); err != nil {
		return spec, true, err
	}
	return spec, true, nil
}

func (c *cmdCtx) check(args []string) error {
	if err := need(args, 1, "check にはファイルを 1 つ渡してください"); err != nil {
		return err
	}
	spec, _, err := readTaskFile(args[0])
	if err != nil {
		return err
	}
	_, rep := c.a.Check(spec.Scenario, spec.Triggers)
	if !rep.OK() {
		return &app.ProblemsError{Report: rep}
	}
	printJSON(c.io.Out, rep)
	return nil
}

func (c *cmdCtx) run(args []string) error {
	if err := need(args, 1, "run にはシナリオのファイルを 1 つ渡してください"); err != nil {
		return err
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	r, err := c.a.RunScenario(c.ctx, b)
	if err != nil {
		return err
	}
	if r.Status != store.RunSucceeded {
		return fmt.Errorf("実行が止まりました(手順 %s): %s(実行 ID %s)", r.ErrorStep, r.Error, r.ID)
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
		vs, err := c.a.TaskViews()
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
		runs, err := c.a.DB.Runs(id, 100)
		if err != nil {
			return err
		}
		for _, r := range runs {
			r.Scenario = nil
		}
		if runs == nil {
			runs = []*store.Run{}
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
	if !isTask {
		return errors.New("タスクのファイルには title・description・scenario・triggers を書いてください")
	}
	_, rep := c.a.Check(spec.Scenario, spec.Triggers)
	if !rep.OK() {
		return &app.ProblemsError{Report: rep}
	}
	if !*yes {
		fmt.Fprintf(c.io.Err, "タスク「%s」\n%s", spec.Title, app.DescribeReport(rep, spec.Triggers))
		fmt.Fprint(c.io.Err, "この内容で保存しますか? [y/N] ")
		line, _ := bufio.NewReader(c.io.In).ReadString('\n')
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
		s, err := c.a.DB.Secrets()
		if err != nil {
			return err
		}
		printJSON(c.io.Out, s)
		return nil
	}
	if err := need(args, 2, "secret "+sub+" にはオリジンと名前を渡してください"); err != nil {
		return err
	}
	ref := store.SecretRef{Origin: args[0], Name: args[1]}
	exists, err := c.a.DB.HasSecretRef(ref)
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
		return c.a.SetSecret(ref.Origin, ref.Name, v)
	case "delete":
		return c.a.DeleteSecret(ref.Origin, ref.Name)
	}
	return usageError("secret " + sub + " はありません")
}

// readSecret は秘密情報の値を読む。値はコマンドの引数に載せない(ほかのプロセスから見えるため)。
func (c *cmdCtx) readSecret() (string, error) {
	if c.io.ReadSecret != nil {
		return c.io.ReadSecret()
	}
	line, err := bufio.NewReader(c.io.In).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

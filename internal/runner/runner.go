// Package runner はシナリオを動かす。
//
// 操作の出力・待ちの期限・try の結果を記録(Journal)するので、同じ記録で動かし直すと止まったところから続く。
// 記録のキーには foreach の要素と操作の引数のハッシュが入るので、入力が変わったところは記録を使わずに動かし直す。
package runner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/expr"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/scenario"
)

// Journal は実行の記録。終わったステップの出力を JSON で持つ。
type Journal interface {
	Get(key string) (json.RawMessage, bool, error)
	Put(key string, value json.RawMessage) error
}

// startedSuffix は、外に影響が残る操作を始めたことを記録するキーの末尾。
// 値が true なら、動いたかどうか分からないまま止まったことを表す。
const startedSuffix = "!"

// ErrNotInterrupted は、直そうとした記録が、動いたか分からない操作のものではないこと。
var ErrNotInterrupted = errors.New("動いたか分からない操作の記録ではありません")

// ResolveEffect は、外に影響が残る操作が動いたか分からないまま止まった記録を直す。
// done なら動いたとして出力を null で記録し、そうでなければ次に動かし直す。
func ResolveEffect(j Journal, key string, done bool) error {
	started, ok, err := j.Get(key + startedSuffix)
	if err != nil {
		return err
	}
	if !ok || string(started) != "true" {
		return fmt.Errorf("%w: %s", ErrNotInterrupted, key)
	}
	if done {
		return j.Put(key, json.RawMessage("null"))
	}
	return j.Put(key+startedSuffix, json.RawMessage("false"))
}

// Event は実行の経過。
type Event struct {
	Time time.Time `json:"time"`
	// Type は start(操作や待ちを始めた)、done(終えた。出力は記録の Key にある)、error(ステップが失敗した)、
	// skip(試しに動かしたので、操作を動かさなかった)、state(実行の状態が変わった)。
	// サービスは wait(待ち終わる日時が変わった)、investigation(失敗の調査が進んだ)、report(結果を会話に足した)も足す。
	Type string `json:"type"`
	// Key は記録のキー。state では、動いたか分からないまま止まった操作の記録のキー。
	Key string `json:"key,omitempty"`
	// Path はシナリオの中のステップの位置。state では止まったステップの位置。
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
	// Until は待ちの期限。
	Until *time.Time `json:"until,omitempty"`
	// State は state の新しい状態。
	State string `json:"state,omitempty"`
}

// StepError はステップの失敗。Path は失敗したステップのシナリオの中の位置。
type StepError struct {
	Path    string
	Message string
	Err     error
}

func (e *StepError) Error() string { return e.Message }
func (e *StepError) Unwrap() error { return e.Err }

// Interrupted は、外に影響が残る操作が、動いたかどうか分からないまま前回止まったこと。
// try では受け止めず、実行を止める。ResolveEffect で記録を直してから動かし直す。
type Interrupted struct{ Key string }

func (e *Interrupted) Error() string {
	return fmt.Sprintf("前回は動いたかどうか分からないまま止まりました: %s", e.Key)
}

// Runner は 1 回の実行。
type Runner struct {
	Scenario *scenario.Scenario
	Journal  Journal
	Env      *op.Env
	// Trial なら試しに動かす。scenario.Flow.Trial でない操作は動かさずに経過に残し、その出力を使うステップで止める。
	Trial bool
	// Event は経過を受け取る。nil なら捨てる。
	Event func(Event)
	// Now と Sleep はテストで差し替える。nil なら実時間。
	Now   func() time.Time
	Sleep func(ctx context.Context, until time.Time) error

	mu sync.Mutex
	// trial は、試しに動かすときも動かす操作のステップの位置。
	trial map[string]bool
}

// Run はシナリオを params で動かし、output を返す。
func (r *Runner) Run(ctx context.Context, params map[string]any) (any, error) {
	if r.Trial {
		r.trial = trialSteps(r.Scenario)
	}
	if l := r.Scenario.Login; l != nil {
		ctx = op.WithLogin(ctx, op.Login{When: l.When})
	}
	return r.block(ctx, r.Scenario.Block, expr.Scope(params), "", r.Scenario.Path)
}

// block はブロックの中を動かし、output を返す。scope は書き換えない。
func (r *Runner) block(ctx context.Context, b scenario.Block, scope expr.Scope, prefix, path string) (any, error) {
	inner := scope.Clone()
	for _, step := range b.Steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info := scenario.Info(step)
		key := prefix + info.ID
		out, err := r.step(ctx, step, inner, key)
		if err != nil {
			return nil, r.fail(info, key, err)
		}
		if scenario.HasOutput(step) {
			inner[info.ID] = out
		}
	}
	if b.Output == nil {
		return nil, nil
	}
	v, err := b.Output.Eval(inner)
	if err != nil {
		return nil, &StepError{Path: path, Message: err.Error(), Err: err}
	}
	return v, nil
}

// fail はエラーに、どのステップで起きたかを付ける。内側のステップで付けたものはそのまま返す。
func (r *Runner) fail(b scenario.Base, key string, err error) error {
	var se *StepError
	if errors.As(err, &se) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	r.emit(Event{Type: "error", Key: key, Path: b.Path, Error: err.Error()})
	return &StepError{Path: b.Path, Message: err.Error(), Err: err}
}

func (r *Runner) step(ctx context.Context, step scenario.Step, scope expr.Scope, key string) (any, error) {
	switch s := step.(type) {
	case *scenario.OpStep:
		return r.op(ctx, s, scope, key)
	case *scenario.IfStep:
		c, err := s.If.Eval(scope)
		if err != nil {
			return nil, err
		}
		ok, err := expr.Bool(c)
		if err != nil {
			return nil, err
		}
		if ok {
			return r.block(ctx, s.Then, scope, key+".", s.Path)
		}
		if s.Else != nil {
			return r.block(ctx, *s.Else, scope, key+".", s.Path)
		}
		return nil, nil
	case *scenario.ForeachStep:
		return r.foreach(ctx, s, scope, key)
	case *scenario.WhileStep:
		state, err := s.State.Eval(scope)
		if err != nil {
			return nil, err
		}
		for i := 0; ; i++ {
			inner := scope.With(s.As, state)
			c, err := s.While.Eval(inner)
			if err != nil {
				return nil, err
			}
			if ok, err := expr.Bool(c); err != nil || !ok {
				return state, err
			}
			if state, err = r.block(ctx, scenario.Block{Steps: s.Steps, Output: s.Next}, inner, key+"["+strconv.Itoa(i)+"].", s.Path); err != nil {
				return nil, err
			}
		}
	case *scenario.WaitStep:
		return nil, r.wait(ctx, s, key)
	case *scenario.CallStep:
		args, err := s.Args.Eval(scope)
		if err != nil {
			return nil, err
		}
		f := r.Scenario.Functions[s.Function]
		return r.block(ctx, f.Block, args.(map[string]any), key+".", f.Path)
	case *scenario.TryStep:
		v, _, err := r.once(ctx, key, false, func() (any, error) {
			value, err := r.block(ctx, s.Block, scope, key+".", s.Path)
			var interrupted *Interrupted
			if errors.As(err, &interrupted) || ctx.Err() != nil {
				return nil, err
			}
			if err != nil {
				return map[string]any{"ok": false, "error": err.Error()}, nil
			}
			return map[string]any{"ok": true, "value": value}, nil
		})
		return v, err
	case *scenario.FailStep:
		v, err := s.Fail.Eval(scope)
		if err != nil {
			return nil, err
		}
		return nil, errors.New(expr.Text(v))
	}
	return nil, fmt.Errorf("知らないステップです: %T", step)
}

func (r *Runner) op(ctx context.Context, s *scenario.OpStep, scope expr.Scope, key string) (any, error) {
	v, err := s.Args.Eval(scope)
	if err != nil {
		return nil, err
	}
	args := v.(map[string]any)
	hash, err := Digest(args)
	if err != nil {
		return nil, err
	}
	key += ":" + hash
	if err := s.Spec.CheckArgs(args); err != nil {
		return nil, err
	}
	if r.Trial && !r.trial[s.Path] {
		r.emit(Event{Type: "skip", Key: key, Path: s.Path})
		return expr.Unavailable{Reason: "試しに動かしたので " + s.Op + " は動かしていません"}, nil
	}
	out, fresh, err := r.once(ctx, key, s.Spec.Effect, func() (any, error) {
		r.emit(Event{Type: "start", Key: key, Path: s.Path})
		call := &op.Call{Args: args, Env: r.Env}
		out, err := s.Spec.Run(ctx, call)
		if l, ok := op.LoginOf(ctx); ok && !l.Active && errors.Is(err, op.ErrLoginRequired) {
			if err := r.login(ctx); err != nil {
				return nil, fmt.Errorf("ログインし直せません: %w", err)
			}
			out, err = s.Spec.Run(ctx, call)
		}
		if err != nil {
			return nil, r.Env.Redact(err)
		}
		return out, nil
	})
	if err == nil && fresh {
		r.emit(Event{Type: "done", Key: key, Path: s.Path})
	}
	return out, err
}

// login はシナリオの login の関数でログインし直す。関数の中ではログインのページが出ていても止めない。
// 記録のキーは毎回変えて、前にログインしたときの記録を使わずに動かす。
func (r *Runner) login(ctx context.Context) error {
	l := r.Scenario.Login
	f := r.Scenario.Functions[l.Call]
	ctx = op.WithLogin(ctx, op.Login{When: l.When, Active: true})
	_, err := r.block(ctx, f.Block, expr.Scope{}, "login@"+rand.Text()+".", f.Path)
	return err
}

func (r *Runner) wait(ctx context.Context, s *scenario.WaitStep, key string) error {
	v, _, err := r.once(ctx, key, false, func() (any, error) {
		return s.Wait.After(r.now()).Format(time.RFC3339Nano), nil
	})
	if err != nil {
		return err
	}
	until, err := time.Parse(time.RFC3339Nano, expr.Text(v))
	if err != nil {
		return err
	}
	r.emit(Event{Type: "start", Key: key, Path: s.Path, Until: &until})
	if r.Sleep != nil {
		err = r.Sleep(ctx, until)
	} else {
		err = SleepUntil(ctx, until)
	}
	if err == nil {
		r.emit(Event{Type: "done", Key: key, Path: s.Path})
	}
	return err
}

// foreach は各回を concurrency 個まで同時に動かす。失敗したら新しい回は始めず、動いている回を待つ。
func (r *Runner) foreach(ctx context.Context, s *scenario.ForeachStep, scope expr.Scope, key string) (any, error) {
	v, err := s.Foreach.Eval(scope)
	if err != nil {
		return nil, err
	}
	items, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("foreach が配列ではありません: %s", expr.Text(v))
	}
	keys, err := itemKeys(key, items)
	if err != nil {
		return nil, err
	}
	outputs := make([]any, len(items))
	var (
		mu    sync.Mutex
		next  int
		first error
		wg    sync.WaitGroup
	)
	take := func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		if first != nil || next >= len(items) {
			return 0, false
		}
		next++
		return next - 1, true
	}
	for range min(s.Concurrency, len(items)) {
		wg.Go(func() {
			for {
				i, ok := take()
				if !ok {
					return
				}
				out, err := r.block(ctx, s.Block, scope.With(s.As, items[i]), keys[i], s.Path)
				mu.Lock()
				if err != nil && first == nil {
					first = err
				}
				outputs[i] = out
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	return outputs, nil
}

// once は、記録にあればその出力を返し、なければ act を動かして記録する。fresh は act を動かしたか。
// 記録は JSON なので、初回も JSON を通した値を返し、再開時と同じ値にする。effect なら開始も記録し、
// 動いたあと記録する前に止まったときは、二重に動かさずに Interrupted を返す。
func (r *Runner) once(ctx context.Context, key string, effect bool, act func() (any, error)) (value any, fresh bool, err error) {
	raw, ok, err := r.Journal.Get(key)
	if err != nil {
		return nil, false, err
	}
	if ok {
		value, err = decode(raw)
		return value, false, err
	}
	started := key + startedSuffix
	if effect {
		raw, ok, err := r.Journal.Get(started)
		if err != nil {
			return nil, false, err
		}
		if ok && string(raw) == "true" {
			return nil, false, &Interrupted{Key: key}
		}
		if err := r.Journal.Put(started, json.RawMessage("true")); err != nil {
			return nil, false, err
		}
	}
	out, err := act()
	if err == nil {
		raw, err = json.Marshal(out)
	}
	if err != nil {
		var interrupted *Interrupted
		if effect && !errors.As(err, &interrupted) && ctx.Err() == nil {
			// エラーで終わったなら止まったわけではないので、次は動かし直してよい。
			// 止められたときは、操作が途中まで動いたかもしれないので、そのままにする
			if perr := r.Journal.Put(started, json.RawMessage("false")); perr != nil {
				return nil, false, errors.Join(err, perr)
			}
		}
		return nil, false, err
	}
	if err := r.Journal.Put(key, raw); err != nil {
		return nil, false, err
	}
	value, err = decode(raw)
	return value, true, err
}

func (r *Runner) emit(e Event) {
	if r.Event == nil {
		return
	}
	e.Time = r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Event(e)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func decode(raw json.RawMessage) (any, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return v, nil
}

// Digest は値の JSON の短いハッシュ。
func Digest(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8]), nil
}

// itemKeys は foreach の各回の記録のキー。添字ではなく要素の中身で決める。
func itemKeys(key string, items []any) ([]string, error) {
	seen := map[string]int{}
	keys := make([]string, len(items))
	for i, item := range items {
		h, err := Digest(item)
		if err != nil {
			return nil, err
		}
		seen[h]++
		if n := seen[h]; n > 1 {
			h += "#" + strconv.Itoa(n)
		}
		keys[i] = key + "[" + h + "]."
	}
	return keys, nil
}

// SleepUntil は until の時刻まで待つ。PC が眠っていた間も数えるように、壁時計で区切って確かめる。
func SleepUntil(ctx context.Context, until time.Time) error {
	for {
		left := time.Until(until.Round(0))
		if left <= 0 {
			return nil
		}
		t := time.NewTimer(min(left, time.Minute))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// trialSteps は、試しに動かすときも動かす操作のステップの位置を返す。関数の中のステップは、どこから呼んでも動かすものに限る。
func trialSteps(s *scenario.Scenario) map[string]bool {
	out := map[string]bool{}
	for _, f := range scenario.Flows(s, nil) {
		if v, seen := out[f.Path]; !seen || v {
			out[f.Path] = f.Trial
		}
	}
	return out
}

// Package runner はシナリオを動かす。
//
// 操作の出力・待ちの期限・try の結果を記録(Journal)するので、同じ記録で動かし直すと止まったところから続く。
// 記録のキーには foreach の要素と操作の引数のハッシュが入るので、入力が変わったところは記録を使わずに動かし直す。
package runner

import (
	"context"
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

// StartedSuffix は、外に影響が残る操作を始めたことを記録するキーの末尾。
// 値が true なら、動いたかどうか分からないまま止まったことを表す。
const StartedSuffix = "!"

// Event は実行の経過。
type Event struct {
	Time time.Time `json:"time"`
	// Type は start(操作や待ちを始めた)、done(終えた)、error(ステップが失敗した)。
	Type string `json:"type"`
	// Key は記録のキー。
	Key string `json:"key"`
	// Path はシナリオの中のステップの位置。
	Path   string          `json:"path"`
	Output json.RawMessage `json:"output,omitempty"`
	Error  string          `json:"error,omitempty"`
	// Until は待ちの期限。
	Until *time.Time `json:"until,omitempty"`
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
// try では受け止めず、実行を止める。記録の Key+StartedSuffix を直してから動かし直す。
type Interrupted struct{ Key string }

func (e *Interrupted) Error() string {
	return fmt.Sprintf("前回は動いたかどうか分からないまま止まりました: %s", e.Key)
}

// Runner は 1 回の実行。
type Runner struct {
	Scenario *scenario.Scenario
	Journal  Journal
	Env      *op.Env
	// Event は経過を受け取る。nil なら捨てる。
	Event func(Event)
	// Now と Sleep はテストで差し替える。nil なら実時間。
	Now   func() time.Time
	Sleep func(ctx context.Context, until time.Time) error

	mu sync.Mutex
}

// Run はシナリオを params で動かし、output を返す。
func (r *Runner) Run(ctx context.Context, params map[string]any) (any, error) {
	return r.call(ctx, &r.Scenario.Procedure, expr.Scope(params), "")
}

func (r *Runner) call(ctx context.Context, p *scenario.Procedure, params expr.Scope, prefix string) (any, error) {
	scope := params.Clone()
	if err := r.steps(ctx, p.Steps, scope, prefix); err != nil {
		return nil, err
	}
	return r.result(p.Output, scope, p.Path+"/output")
}

func (r *Runner) steps(ctx context.Context, steps []scenario.Step, scope expr.Scope, prefix string) error {
	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}
		b := scenario.Info(step)
		key := prefix + b.ID
		out, err := r.step(ctx, step, scope, key)
		if err != nil {
			return r.fail(b, key, err)
		}
		if scenario.HasOutput(step) {
			scope[b.ID] = out
		}
	}
	return nil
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
		block := &s.Then
		if !ok {
			if s.Else == nil {
				return nil, nil
			}
			block = s.Else
		}
		inner := scope.Clone()
		if err := r.steps(ctx, block.Steps, inner, key+"."); err != nil {
			return nil, err
		}
		return r.result(block.Output, inner, s.Path)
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
			if err := r.steps(ctx, s.Steps, inner, key+"["+strconv.Itoa(i)+"]."); err != nil {
				return nil, err
			}
			if state, err = s.Next.Eval(inner); err != nil {
				return nil, err
			}
		}
	case *scenario.WaitStep:
		return nil, r.wait(ctx, s, key)
	case *scenario.CallStep:
		f := r.Scenario.Functions[s.Function]
		args := expr.Scope{}
		for name, e := range s.Args {
			v, err := e.Eval(scope)
			if err != nil {
				return nil, err
			}
			args[name] = v
		}
		return r.call(ctx, f, args, key+".")
	case *scenario.TryStep:
		return r.once(ctx, key, false, func() (any, error) {
			inner := scope.Clone()
			err := r.steps(ctx, s.Try, inner, key+".")
			var interrupted *Interrupted
			if errors.As(err, &interrupted) || ctx.Err() != nil {
				return nil, err
			}
			if err != nil {
				return map[string]any{"ok": false, "error": err.Error()}, nil
			}
			value, err := r.result(s.Output, inner, s.Path)
			if err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "value": value}, nil
		})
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
	args := make(map[string]any, len(s.Args))
	for name, e := range s.Args {
		v, err := e.Eval(scope)
		if err != nil {
			return nil, err
		}
		args[name] = v
	}
	hash, err := digest(args)
	if err != nil {
		return nil, err
	}
	key += ":" + hash
	return r.once(ctx, key, s.Spec.Effect, func() (any, error) {
		if err := s.Spec.CheckArgs(args); err != nil {
			return nil, err
		}
		r.emit(Event{Type: "start", Key: key, Path: s.Path})
		call := &op.Call{Args: args, Env: r.Env}
		out, err := s.Spec.Run(ctx, call)
		if err != nil {
			return nil, call.Redact(err)
		}
		return out, nil
	}, func(raw json.RawMessage) {
		r.emit(Event{Type: "done", Key: key, Path: s.Path, Output: raw})
	})
}

func (r *Runner) wait(ctx context.Context, s *scenario.WaitStep, key string) error {
	v, err := r.once(ctx, key, false, func() (any, error) {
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
		err = sleepUntil(ctx, until)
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
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i, ok := take()
				if !ok {
					return
				}
				inner := scope.With(s.As, items[i])
				err := r.steps(ctx, s.Steps, inner, keys[i])
				var out any
				if err == nil {
					out, err = r.result(s.Output, inner, s.Path)
				}
				mu.Lock()
				if err != nil && first == nil {
					first = err
				}
				outputs[i] = out
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return nil, first
	}
	return outputs, nil
}

// result は式を評価する。式がなければ null。
func (r *Runner) result(e expr.Expr, scope expr.Scope, path string) (any, error) {
	if e == nil {
		return nil, nil
	}
	v, err := e.Eval(scope)
	if err != nil {
		return nil, &StepError{Path: path, Message: err.Error(), Err: err}
	}
	return v, nil
}

// once は、記録にあればその出力を返し、なければ act を動かして記録する。記録は JSON なので、
// 初回も JSON を通した値を返し、再開時と同じ値にする。effect なら開始も記録し、
// 動いたあと記録する前に止まったときは、二重に動かさずに Interrupted を返す。
func (r *Runner) once(ctx context.Context, key string, effect bool, act func() (any, error), done ...func(json.RawMessage)) (any, error) {
	if raw, ok, err := r.Journal.Get(key); err != nil || ok {
		if err != nil {
			return nil, err
		}
		return decode(raw)
	}
	started := key + StartedSuffix
	if effect {
		raw, ok, err := r.Journal.Get(started)
		if err != nil {
			return nil, err
		}
		if ok && string(raw) == "true" {
			return nil, &Interrupted{Key: key}
		}
		if err := r.Journal.Put(started, json.RawMessage("true")); err != nil {
			return nil, err
		}
	}
	out, err := act()
	var raw json.RawMessage
	if err == nil {
		raw, err = json.Marshal(out)
	}
	if err != nil {
		var interrupted *Interrupted
		if effect && !errors.As(err, &interrupted) && ctx.Err() == nil {
			// エラーで終わったなら止まったわけではないので、次は動かし直してよい。
			// 止められたときは、操作が途中まで動いたかもしれないので、そのままにする
			if perr := r.Journal.Put(started, json.RawMessage("false")); perr != nil {
				return nil, errors.Join(err, perr)
			}
		}
		return nil, err
	}
	if err := r.Journal.Put(key, raw); err != nil {
		return nil, err
	}
	for _, f := range done {
		f(raw)
	}
	return decode(raw)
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

func digest(v any) (string, error) {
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
		h, err := digest(item)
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

// sleepUntil は until の時刻まで待つ。PC が眠っていた間も数えるように、壁時計で区切って確かめる。
func sleepUntil(ctx context.Context, until time.Time) error {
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

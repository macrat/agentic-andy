package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

// failing は t.fail が失敗するタスクを登録したサービスを開く。
type failing struct {
	t        *testing.T
	dir      string
	tmp      string
	s        *Service
	notified chan Investigation
}

const failingTask = `{"scenario":{"steps":[{"id":"x","op":"t.fail","args":{"value":1}}]}}`

var failingFamily = op.Family{Specs: []*op.Spec{
	{Name: "t.fail", Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
		return nil, errors.New("見つかりません")
	}},
	{Name: "t.ok", Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
		return c.Args["value"], nil
	}},
}}

func newFailing(t *testing.T, investigator func(context.Context, investigate.Input) (investigate.Report, error)) *failing {
	f := &failing{t: t, dir: t.TempDir(), tmp: t.TempDir(), notified: make(chan Investigation, 10)}
	f.open(investigator)
	t.Cleanup(func() { f.s.Close() })
	ctx := context.Background()
	d, err := f.s.PutDraft(ctx, "a", []byte(failingTask))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Approve(ctx, "a", d.Version); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *failing) open(investigator func(context.Context, investigate.Input) (investigate.Report, error)) {
	s, err := Open(Options{Dir: f.dir, TempDir: f.tmp, Secrets: &secrets.Memory{}, Families: []op.Family{failingFamily},
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Investigate: investigator,
		Announce: func(v Investigation) (json.RawMessage, error) {
			f.notified <- v
			return json.Marshal(v.Run)
		}})
	if err != nil {
		f.t.Fatal(err)
	}
	f.s = s
}

// fail はタスクを動かし、失敗した実行の ID を返す。
func (f *failing) fail() string {
	f.t.Helper()
	ctx := context.Background()
	id, err := f.s.Start(ctx, "a", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *failing) wait() Investigation {
	f.t.Helper()
	select {
	case v := <-f.notified:
		return v
	case <-time.After(5 * time.Second):
		f.t.Fatal("調査が終わりません")
		return Investigation{}
	}
}

const fixedTask = `{"scenario":{"steps":[{"id":"x","op":"t.ok","args":{"value":1}}]}}`

func TestFailedRunIsInvestigatedAndFixed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var calls atomic.Int32
	var got investigate.Input
	f := newFailing(t, func(ctx context.Context, in investigate.Input) (investigate.Report, error) {
		calls.Add(1)
		got = in
		if err := in.Check([]byte(`{"scenario":{"steps":[{"id":"x","op":"t.nothing"}]}}`)); err == nil {
			t.Error("Check accepted an unknown op")
		}
		return investigate.Report{Cause: "原因", Fix: "直し方", Action: investigate.Edit, Proposal: json.RawMessage(fixedTask)}, nil
	})
	id := f.fail()
	v := f.wait()
	if v.Run != id || v.Task != "a" || v.State != store.InvestigationDone || v.Cause != "原因" || v.Action != investigate.Edit || v.RepeatOf != "" {
		t.Fatalf("investigation = %+v", v)
	}
	if got.Task != "a" || !strings.Contains(string(got.Error), "見つかりません") ||
		!strings.Contains(string(got.Error), `"/steps/0"`) || got.Current == nil || got.Schema == nil || len(got.Events) == 0 || got.Files == nil {
		t.Errorf("input = %+v", got)
	}
	if stored, err := f.s.Investigation(ctx, id); err != nil || stored.Cause != "原因" {
		t.Errorf("Investigation = %+v, %v", stored, err)
	}

	// 同じ失敗は調べ直さず、前の結果を使う
	again := f.fail()
	v = f.wait()
	if v.Run != again || v.RepeatOf != id || v.Cause != "原因" || calls.Load() != 1 {
		t.Errorf("repeat = %+v, calls = %d", v, calls.Load())
	}

	task, rev, err := f.s.ApplyFix(ctx, again)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := f.s.Task(ctx, "a")
	if err != nil || task != "a" || detail.Draft == nil || detail.Draft.Version != rev.Version {
		t.Fatalf("Task = %s, %+v, %v", task, detail, err)
	}
	// 知らせは会話に足してある
	if chat, err := f.s.Chat(ctx); err != nil || len(chat) != 2 || string(chat[1]) != `"`+again+`"` {
		t.Errorf("Chat = %s, %v", chat, err)
	}
}

func TestInvestigationFailureCanBeRetried(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var fail atomic.Bool
	fail.Store(true)
	f := newFailing(t, func(ctx context.Context, in investigate.Input) (investigate.Report, error) {
		if fail.Load() {
			return investigate.Report{}, errors.New("LLM の設定がありません")
		}
		return investigate.Report{Cause: "原因", Fix: "動かし直す", Action: investigate.Retry, Proposal: json.RawMessage(fixedTask)}, nil
	})
	id := f.fail()
	v := f.wait()
	if v.State != store.InvestigationFailed || v.Error != "LLM の設定がありません" {
		t.Fatalf("investigation = %+v", v)
	}
	if _, _, err := f.s.ApplyFix(ctx, id); !errors.Is(err, ErrConflict) {
		t.Errorf("ApplyFix without proposal: %v", err)
	}
	fail.Store(false)
	if err := f.s.Reinvestigate(ctx, id); err != nil {
		t.Fatal(err)
	}
	v = f.wait()
	// Retry には直したタスクを付けない
	if v.State != store.InvestigationDone || v.Action != investigate.Retry || v.Proposal != nil {
		t.Errorf("retried = %+v", v)
	}
}

func TestInvalidProposalFailsInvestigation(t *testing.T) {
	t.Parallel()
	f := newFailing(t, func(ctx context.Context, in investigate.Input) (investigate.Report, error) {
		return investigate.Report{Cause: "c", Fix: "f", Action: investigate.Edit, Proposal: json.RawMessage(`{"scenario":{}}`)}, nil
	})
	f.fail()
	if v := f.wait(); v.State != store.InvestigationFailed || !strings.Contains(v.Error, "正しくありません") {
		t.Errorf("investigation = %+v", v)
	}
}

func TestPendingInvestigationResumesAfterRestart(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	f := newFailing(t, func(ctx context.Context, in investigate.Input) (investigate.Report, error) {
		started <- struct{}{}
		<-ctx.Done()
		return investigate.Report{}, ctx.Err()
	})
	id := f.fail()
	<-started
	f.s.Close()
	if len(f.notified) != 0 {
		t.Fatal("notified a cancelled investigation")
	}
	f.open(func(ctx context.Context, in investigate.Input) (investigate.Report, error) {
		return investigate.Report{Cause: "c", Fix: "f", Action: investigate.Manual}, nil
	})
	if v := f.wait(); v.Run != id || v.State != store.InvestigationDone {
		t.Errorf("investigation = %+v", v)
	}
}

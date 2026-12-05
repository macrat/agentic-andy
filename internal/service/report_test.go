package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

// reporting は、知らせと会話に足した報告を覚えるサービス。
type reporting struct {
	*Service
	mu      sync.Mutex
	notices []Notice
}

func (r *reporting) noticed() []Notice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Notice(nil), r.notices...)
}

var valueSpecs = []*op.Spec{
	{Name: "t.value", Traceless: true, Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) { return c.Args["value"], nil }},
	{Name: "t.fail", Traceless: true, Run: func(context.Context, *op.Call) (any, error) { return nil, errors.New("壊れました") }},
}

func openReporting(t *testing.T, sleep func(context.Context, time.Time) error) *reporting {
	t.Helper()
	r := &reporting{}
	s, err := Open(Options{Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: &secrets.Memory{}, Families: []op.Family{{Specs: valueSpecs}},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Sleep: sleep,
		Report: func(run RunSummary) (json.RawMessage, error) {
			return json.Marshal(map[string]any{"report": run.ID, "state": run.State, "automatic": run.Automatic})
		},
		Notify: func(n Notice) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notices = append(r.notices, n)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r.Service = s
	return r
}

// 自動の起動で終わった実行だけを会話で報告する。頼んで動かした実行と、試しと、失敗は報告しない。
func TestAutomaticRunIsReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openReporting(t, nil)
	approve(t, s.Service, "a", `{"scenario":{"steps":[{"id":"x","op":"t.value","args":{"value":1}}],"output":{"$ref":"x"}}}`)
	waitState(t, s.Service, start(t, s.Service, "a"), store.Done)
	trial, err := s.Trial(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, s.Service, trial, store.Done)
	auto, err := s.startAutomatic("a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r := waitState(t, s.Service, auto, store.Done); !r.Automatic {
		t.Errorf("自動の起動の印がありません: %+v", r.RunSummary)
	}
	chat, err := s.Chat(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat) != 1 || string(chat[0]) != `{"automatic":true,"report":"`+auto+`","state":"done"}` {
		t.Errorf("会話 = %s", chat)
	}
}

// 試しではない実行が失敗したときと、下書きを置いたときに知らせる。
func TestNotices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openReporting(t, nil)
	approve(t, s.Service, "broken", `{"scenario":{"steps":[{"id":"x","op":"t.fail"}]}}`)
	trial, err := s.Trial(ctx, "broken", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, s.Service, trial, store.Failed)
	id := start(t, s.Service, "broken")
	waitState(t, s.Service, id, store.Failed)
	want := []Notice{
		{Kind: NoticeApproval, Task: "broken"},
		{Kind: NoticeFailed, Task: "broken", Run: id, Message: "壊れました"},
	}
	if got := s.noticed(); len(got) != len(want) || got[0] != want[0] || got[1].Kind != want[1].Kind || got[1].Run != id {
		t.Errorf("知らせ = %+v, want %+v", got, want)
	}
}

// 失敗した実行を見送ると、続けられなくなり、作業フォルダが消え、エラーは残る。
func TestSkip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openReporting(t, nil)
	approve(t, s.Service, "broken", `{"scenario":{"steps":[{"id":"x","op":"t.fail"}]}}`)
	approve(t, s.Service, "ok", `{"scenario":{"steps":[{"id":"x","op":"t.value","args":{"value":1}}]}}`)
	id := start(t, s.Service, "broken")
	waitState(t, s.Service, id, store.Failed)
	if _, err := os.Stat(s.workdir(id)); err != nil {
		t.Fatalf("失敗した実行の作業フォルダ: %v", err)
	}
	if err := s.Skip(ctx, id); err != nil {
		t.Fatal(err)
	}
	r := waitState(t, s.Service, id, store.Skipped)
	if r.Error == nil {
		t.Error("見送った実行のエラーが消えました")
	}
	if _, err := os.Stat(s.workdir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("見送った実行の作業フォルダ: %v", err)
	}
	if err := s.Resume(ctx, id); !errors.Is(err, ErrConflict) {
		t.Errorf("見送った実行を続けた: %v", err)
	}
	done := start(t, s.Service, "ok")
	waitState(t, s.Service, done, store.Done)
	if err := s.Skip(ctx, done); !errors.Is(err, ErrConflict) {
		t.Errorf("終わった実行を見送った: %v", err)
	}
	if err := s.Skip(ctx, "nothing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ない実行を見送った: %v", err)
	}
}

// 待つステップで待っている間は、待ち終わる日時が見え、待ち終えたら消える。
func TestWaitUntilIsShown(t *testing.T) {
	t.Parallel()
	wake := make(chan struct{})
	waiting := make(chan time.Time, 1)
	s := openReporting(t, func(ctx context.Context, until time.Time) error {
		waiting <- until
		select {
		case <-wake:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	approve(t, s.Service, "a", `{"scenario":{"steps":[{"id":"w","wait":"P3D"},{"id":"x","op":"t.value","args":{"value":1}}]}}`)
	id := start(t, s.Service, "a")
	until := <-waiting
	if d := time.Until(until); d < 71*time.Hour || d > 73*time.Hour {
		t.Errorf("待ち終わる日時 = %v", until)
	}
	r, err := s.Run(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if r.WaitUntil == nil || !r.WaitUntil.Equal(until) {
		t.Errorf("WaitUntil = %v, want %v", r.WaitUntil, until)
	}
	runs, err := s.Runs(context.Background(), "a")
	if err != nil || len(runs) != 1 || runs[0].WaitUntil == nil {
		t.Errorf("一覧の WaitUntil = %+v, %v", runs, err)
	}
	close(wake)
	if r := waitState(t, s.Service, id, store.Done); r.WaitUntil != nil {
		t.Errorf("終わった実行の WaitUntil = %v", r.WaitUntil)
	}
}

// タスクの版ごとに、いちばん新しく試しに動かした実行が引ける。版を変えると前の版の試しは出ない。
func TestRevisionShowsLatestTrial(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openReporting(t, nil)
	rev, err := s.PutDraft(ctx, "a", []byte(`{"scenario":{"steps":[{"id":"x","op":"t.value","args":{"value":1}}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.Trial(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, s.Service, first, store.Done)
	second, err := s.Trial(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, s.Service, second, store.Done)
	task, err := s.Task(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if task.Draft.Trial == nil || task.Draft.Trial.ID != second || task.Draft.Trial.Version != rev.Version {
		t.Errorf("Draft.Trial = %+v, want %s", task.Draft.Trial, second)
	}
	if _, err := s.PutDraft(ctx, "a", []byte(`{"scenario":{"steps":[{"id":"x","op":"t.value","args":{"value":2}}]}}`)); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(ctx, "a"); task.Draft.Trial != nil {
		t.Errorf("変えた版の Trial = %+v", task.Draft.Trial)
	}
}

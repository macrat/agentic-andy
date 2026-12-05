package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

func TestUnfinishedRunResumesAfterRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	release := make(chan struct{})
	var calls atomic.Int32
	tmp := t.TempDir()
	family := op.Family{Specs: []*op.Spec{
		{Name: "t.step", Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
			calls.Add(1)
			select {
			case <-release:
				return c.Args["value"], nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}},
	}}
	open := func() *Service {
		s, err := Open(Options{Dir: dir, Secrets: &secrets.Memory{}, Families: []op.Family{family}, TempDir: tmp,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	d, err := s.PutDraft(ctx, "a", []byte(`{"scenario":{"steps":[{"id":"x","op":"t.step","args":{"value":1}}],"output":{"$ref":"x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "a", d.Version); err != nil {
		t.Fatal(err)
	}
	id, err := s.Start(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	s.Close()

	close(release)
	s = open()
	defer s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		r, err := s.Run(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if r.State == store.Done {
			if string(r.Output) != "1" || calls.Load() != 2 {
				t.Errorf("output = %s, calls = %d", r.Output, calls.Load())
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %s", r.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 閉じる途中で終わり切った実行は running のまま残さず、次に開いたときに動かし直さない。
func TestRunFinishedWhileClosingIsDone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, tmp := t.TempDir(), t.TempDir()
	var calls atomic.Int32
	family := op.Family{Specs: []*op.Spec{
		{Name: "t.late", Run: func(ctx context.Context, c *op.Call) (any, error) {
			calls.Add(1)
			<-ctx.Done() // 止められても最後まで動き切る操作
			return "late", nil
		}},
	}}
	open := func() *Service {
		s, err := Open(Options{Dir: dir, Secrets: &secrets.Memory{}, Families: []op.Family{family}, TempDir: tmp,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	d, err := s.PutDraft(ctx, "a", []byte(`{"scenario":{"steps":[{"id":"x","op":"t.late"}],"output":{"$ref":"x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "a", d.Version); err != nil {
		t.Fatal(err)
	}
	id, err := s.Start(ctx, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	s.Close()

	// 開き直す前に記録を見る。開き直すと running の実行は記録から続きを動かすので、残っていたかが見えなくなる
	st, err := store.Open(filepath.Join(dir, "andy.db"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Run(ctx, id)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if r.State != store.Done || string(r.Output) != `"late"` || calls.Load() != 1 {
		t.Errorf("state = %s, output = %s, calls = %d", r.State, r.Output, calls.Load())
	}
}

// TestRunFiles は、作業フォルダが実行ごとに一時ファイルのフォルダにでき、終わった実行のものは消え、
// 再開できる実行のものは残ることを確かめる。
func TestRunFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, tmp := t.TempDir(), t.TempDir()
	family := op.Family{Specs: []*op.Spec{
		{Name: "t.write", Args: []*op.Arg{{Name: "fail"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
			if err := c.Env.Workdir.WriteFile("a.txt", []byte("x"), 0o600); err != nil {
				return nil, err
			}
			if c.Args["fail"] == true {
				return nil, errors.New("失敗")
			}
			return c.Env.Workdir.Name(), nil
		}},
	}}
	open := func() *Service {
		s, err := Open(Options{Dir: dir, TempDir: tmp, Secrets: &secrets.Memory{}, Families: []op.Family{family},
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	d, err := s.PutDraft(ctx, "a", []byte(`{"scenario":{"params":{"fail":{"type":"boolean"}},"steps":[{"id":"x","op":"t.write","args":{"fail":{"$ref":"fail"}}}],"output":{"$ref":"x"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "a", d.Version); err != nil {
		t.Fatal(err)
	}
	wait := func(id string, want store.State) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			r, err := s.Run(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if r.State == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("state = %s, want %s", r.State, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}

	done, err := s.Start(ctx, "a", map[string]any{"fail": false})
	if err != nil {
		t.Fatal(err)
	}
	wait(done, store.Done)
	if r, _ := s.Run(ctx, done); string(r.Output) != `"`+filepath.ToSlash(filepath.Join(tmp, done))+`"` && string(r.Output) != strconv.Quote(filepath.Join(tmp, done)) {
		t.Errorf("workdir = %s, want %s", r.Output, filepath.Join(tmp, done))
	}
	for deadline := time.Now().Add(5 * time.Second); exists(filepath.Join(tmp, done)); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("終わった実行の作業フォルダが残っています")
		}
	}

	failed, err := s.Start(ctx, "a", map[string]any{"fail": true})
	if err != nil {
		t.Fatal(err)
	}
	wait(failed, store.Failed)
	s.Close()

	// 異常終了で残ったものを作っておく
	leftovers := []string{filepath.Join(tmp, "ghost"), filepath.Join(dir, "runs", "ghost"), filepath.Join(dir, "runs", done), filepath.Join(dir, "artifacts", "ghost", "x")}
	for _, p := range leftovers {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s = open()
	defer s.Close()
	for _, p := range leftovers {
		if exists(p) {
			t.Errorf("開いても残っています: %s", p)
		}
	}
	if !exists(filepath.Join(tmp, failed, "a.txt")) {
		t.Fatal("再開できる実行の作業フォルダが消えました")
	}
	if err := s.DeleteRun(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(tmp, failed)) {
		t.Error("消した実行の作業フォルダが残っています")
	}
}

func TestSchedulerPauseSurvivesRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, tmp := t.TempDir(), t.TempDir()
	open := func() *Service {
		s, err := Open(Options{Dir: dir, Secrets: &secrets.Memory{}, TempDir: tmp, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	notify, cancel := s.Subscribe()
	defer cancel()
	if err := s.SetSchedulerPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notify:
	default:
		t.Error("subscribers are not notified")
	}
	s.Close()
	s = open()
	defer s.Close()
	if !s.SchedulerPaused() {
		t.Error("pause is lost")
	}
}

// 読んだタスクを覚えておく数には上限がある。版を変え続けても際限なく増えない。
func TestTaskCacheIsBounded(t *testing.T) {
	t.Parallel()
	family := op.Family{Specs: []*op.Spec{{Name: "t.x", Run: func(context.Context, *op.Call) (any, error) { return nil, nil }}}}
	s, err := Open(Options{Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: &secrets.Memory{}, Families: []op.Family{family},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := range maxLoaded * 2 {
		if _, err := s.load(store.Document{Name: "a", Version: fmt.Sprint(i), Body: []byte(`{"scenario":{"steps":[{"id":"x","op":"t.x"}]}}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.tasks.loaded); n > maxLoaded {
		t.Errorf("覚えているタスク %d 件 > 上限 %d", n, maxLoaded)
	}
}

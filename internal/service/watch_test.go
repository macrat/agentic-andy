package service

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

func TestWatchStartsRunPerFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir, tmp, folder := t.TempDir(), t.TempDir(), t.TempDir()
	family := op.Family{Specs: []*op.Spec{
		{Name: "t.read", Traceless: true, Args: []*op.Arg{{Name: "path"}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			b, err := c.Env.Workdir.ReadFile(c.String("path"))
			return string(b), err
		}},
	}}
	open := func() *Service {
		s, err := Open(Options{Dir: dir, TempDir: tmp, Secrets: &secrets.Memory{}, Families: []op.Family{family}, WatchInterval: 5 * time.Millisecond,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	put := func(name, content string) {
		t.Helper()
		p := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// outputs は終わった実行の、渡されたファイルのパスごとの出力。
	outputs := func(s *Service) map[string]string {
		t.Helper()
		runs, err := s.store.Runs(ctx, store.RunFilter{})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, sum := range runs {
			r, err := s.store.Run(ctx, sum.ID)
			if err != nil {
				t.Fatal(err)
			}
			if r.State != store.Done {
				return nil
			}
			var params struct{ F, Label string }
			var output string
			if err := json.Unmarshal(r.Params, &params); err != nil || params.Label != "x" {
				t.Fatalf("params = %s, %v", r.Params, err)
			}
			if err := json.Unmarshal(r.Output, &output); err != nil {
				t.Fatal(err)
			}
			out[params.F] = output
		}
		return out
	}
	eventually := func(ok func() bool, failure func()) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				failure()
				t.FailNow()
			}
		}
	}
	waitFor := func(s *Service, want map[string]string) {
		t.Helper()
		eventually(func() bool { return maps.Equal(outputs(s), want) },
			func() { t.Errorf("outputs = %v, want %v", outputs(s), want) })
	}
	runs := func(s *Service) int {
		t.Helper()
		list, err := s.Runs(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	// settle は、見張りが何度か数え終わるのを待つ。
	settle := func() { time.Sleep(50 * time.Millisecond) }

	put("old.txt", "old")
	s := open()
	task, _ := json.Marshal(map[string]any{
		"trigger": map[string]any{"watch": map[string]any{"folder": folder, "pattern": "**/*.txt", "param": "f"}, "args": map[string]any{"label": "x"}},
		"scenario": map[string]any{
			"params": map[string]any{"f": map[string]any{"type": "string"}, "label": map[string]any{}},
			"steps":  []any{map[string]any{"id": "r", "op": "t.read", "args": map[string]any{"path": map[string]any{"$ref": "f"}}}},
			"output": map[string]any{"$ref": "r"},
		},
	})
	d, err := s.PutDraft(ctx, "w", task)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"watch:" + folder}; !slices.Equal(d.Flows[0].From, want) {
		t.Errorf("flows = %v, want %v", d.Flows[0].From, want)
	}
	if err := s.Approve(ctx, "w", d.Version); err != nil {
		t.Fatal(err)
	}

	// 見張り始めたときにあったファイルでは起動せず、置かれたファイルで起動する
	put("sub/new.txt", "new")
	put("skip.pdf", "pattern に合わない")
	waitFor(s, map[string]string{"sub/new.txt": "new"})

	// 変わったファイルでも起動する
	put("old.txt", "changed")
	waitFor(s, map[string]string{"sub/new.txt": "new", "old.txt": "changed"})

	// 止まっている間に置かれたファイルでは、次に動き出したときに起動する
	s.Close()
	put("closed.txt", "closed")
	s = open()
	want := map[string]string{"sub/new.txt": "new", "old.txt": "changed", "closed.txt": "closed"}
	waitFor(s, want)

	// 無効にしている間に置かれたファイルでは、有効にしても起動しない
	if err := s.SetEnabled(ctx, "w", false); err != nil {
		t.Fatal(err)
	}
	put("disabled.txt", "disabled")
	settle()
	if err := s.SetEnabled(ctx, "w", true); err != nil {
		t.Fatal(err)
	}
	settle()
	waitFor(s, want)

	// 消えてからまた置かれたファイルでは起動する
	if err := os.Remove(filepath.Join(folder, "closed.txt")); err != nil {
		t.Fatal(err)
	}
	settle()
	put("closed.txt", "again")
	eventually(func() bool { return runs(s) == 4 }, func() { t.Errorf("runs = %d", runs(s)) })

	// 一時停止の間に置かれたファイルでは、再開したときに起動する
	if err := s.SetSchedulerPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	put("paused.txt", "paused")
	settle()
	if n := runs(s); n != 4 {
		t.Errorf("runs while paused = %d", n)
	}
	if err := s.SetSchedulerPaused(ctx, false); err != nil {
		t.Fatal(err)
	}
	eventually(func() bool { return runs(s) == 5 }, func() { t.Errorf("runs after resume = %d", runs(s)) })

	// 試しに動かすときは、いちばん新しいファイルを渡す
	put("trial.txt", "trial")
	settle()
	id, err := s.Trial(ctx, "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	eventually(func() bool { r, _ := s.store.Run(ctx, id); return r.State == store.Done }, func() { r, _ := s.store.Run(ctx, id); t.Errorf("trial = %s %s %s", r.State, r.Error, r.Output) })
	if r, _ := s.store.Run(ctx, id); r.Kind != store.Trial || string(r.Output) != `"trial"` {
		t.Errorf("trial = %+v", r)
	}

	// 消したタスクは見張らない
	if err := s.DeleteTask(ctx, "w"); err != nil {
		t.Fatal(err)
	}
	put("deleted.txt", "deleted")
	settle()
	if n := runs(s); n != 7 {
		t.Errorf("runs after delete = %d", n)
	}
	s.Close()
}

// watchService は、folder を見張って渡されたファイルを読むだけのタスク w を承認したサービスを開く。
func watchService(t *testing.T, folder string) (*Service, string) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	family := op.Family{Specs: []*op.Spec{
		{Name: "t.read", Traceless: true, Args: []*op.Arg{{Name: "path"}}, Run: func(_ context.Context, c *op.Call) (any, error) {
			b, err := c.Env.Workdir.ReadFile(c.String("path"))
			return string(b), err
		}},
	}}
	s, err := Open(Options{Dir: t.TempDir(), TempDir: tmp, Secrets: &secrets.Memory{}, Families: []op.Family{family}, WatchInterval: 5 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	task, _ := json.Marshal(map[string]any{
		"trigger": map[string]any{"watch": map[string]any{"folder": folder, "pattern": "*", "param": "f"}},
		"scenario": map[string]any{
			"params": map[string]any{"f": map[string]any{"type": "string"}},
			"steps":  []any{map[string]any{"id": "r", "op": "t.read", "args": map[string]any{"path": map[string]any{"$ref": "f"}}}},
			"output": map[string]any{"$ref": "r"},
		},
	})
	d, err := s.PutDraft(ctx, "w", task)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Approve(ctx, "w", d.Version); err != nil {
		t.Fatal(err)
	}
	return s, tmp
}

// 自動の起動を同時に何度設定し直しても、止めたあとに見張りが残らない。
func TestConcurrentRescheduleLeavesNoWatcher(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folder := t.TempDir()
	s, _ := watchService(t, folder)
	d, err := s.store.Document(ctx, store.Tasks, "w")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { s.schedule(d, false) })
	}
	wg.Wait()
	if err := s.SetEnabled(ctx, "w", false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // 残った見張りがあれば、何度も数え終わっている
	if runs, err := s.store.Runs(ctx, store.RunFilter{}); err != nil || len(runs) != 0 {
		t.Fatalf("止めたタスクが起動しました: %v, %v", runs, err)
	}
}

// 見張るフォルダのファイルを作業フォルダに写せなければ、作りかけの作業フォルダを残さない。
func TestFailedCopyLeavesNoWorkdir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	folder := t.TempDir()
	s, tmp := watchService(t, folder)
	if err := s.SetEnabled(ctx, "w", false); err != nil {
		t.Fatal(err)
	}
	// ディレクトリは開けて印も取れるが、中身を写すところで失敗する
	if err := os.Mkdir(filepath.Join(folder, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(folder, "dir"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.store.Document(ctx, store.Tasks, "w")
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.load(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.startFileRun(ctx, d, task.Trigger, "dir", stampOf(info), store.Automatic, s.store.CreateRun); err == nil {
		t.Fatal("写せないファイルで起動しました")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("作業フォルダが残っています: %v", left)
	}
}

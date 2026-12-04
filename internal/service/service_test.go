package service

import (
	"context"
	"io"
	"log/slog"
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
	catalog := op.NewCatalog(op.Family{Specs: []*op.Spec{
		{Name: "t.step", Args: []*op.Arg{{Name: "value"}}, Run: func(ctx context.Context, c *op.Call) (any, error) {
			calls.Add(1)
			select {
			case <-release:
				return c.Args["value"], nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}},
	}})
	open := func() *Service {
		s, err := Open(Options{Dir: dir, Secrets: &secrets.Memory{}, Catalog: catalog,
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

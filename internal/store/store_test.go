package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "andy.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func TestApprove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := open(t)
	if err := s.PutDraft(ctx, Document{Name: "a", Body: json.RawMessage(`{"v":1}`), Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDraft(ctx, Document{Name: "a", Body: json.RawMessage(`{"v":2}`), Version: "2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(ctx, "a", "1"); !errors.Is(err, ErrVersion) {
		t.Fatalf("old version: %v", err)
	}
	if _, err := s.Approve(ctx, "b", "1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	d, err := s.Approve(ctx, "a", "2")
	if err != nil || string(d.Body) != `{"v":2}` {
		t.Fatalf("Approve = %v, %v", d, err)
	}
	if _, err := s.Draft(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("draft remains: %v", err)
	}
	list, err := s.Scenarios(ctx)
	if err != nil || len(list) != 1 || list[0].Version != "2" {
		t.Errorf("Scenarios = %v, %v", list, err)
	}
}

func TestRunsPersist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path := open(t)
	if err := s.CreateRun(ctx, Run{ID: "r", Scenario: "a", Body: json.RawMessage(`{}`), Params: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	j := s.Journal("r")
	if err := j.Put("k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if err := j.Put("k", json.RawMessage(`2`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvent(ctx, "r", json.RawMessage(`{"type":"start"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(ctx, "r", Failed, nil, json.RawMessage(`{"message":"x"}`)); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Run(ctx, "r")
	if err != nil || r.State != Failed || string(r.Error) != `{"message":"x"}` || r.Output != nil {
		t.Fatalf("Run = %+v, %v", r, err)
	}
	if v, ok, err := s.Journal("r").Get("k"); !ok || err != nil || string(v) != "2" {
		t.Errorf("journal = %s %v %v", v, ok, err)
	}
	events, err := s.Events(ctx, "r", 0)
	if err != nil || len(events) != 1 {
		t.Errorf("events = %v, %v", events, err)
	}
	if failed, _ := s.Runs(ctx, Failed); len(failed) != 1 {
		t.Errorf("failed runs = %v", failed)
	}
	if running, _ := s.Runs(ctx, Running); len(running) != 0 {
		t.Errorf("running runs = %v", running)
	}
}

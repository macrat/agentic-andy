package store

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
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
	if _, err := s.Document(ctx, Drafts, "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("draft remains: %v", err)
	}
	list, err := s.Documents(ctx, Tasks)
	if err != nil || len(list) != 1 || list[0].Version != "2" {
		t.Errorf("Scenarios = %v, %v", list, err)
	}
}

func TestRunsPersist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, path := open(t)
	if err := s.CreateRun(ctx, Run{ID: "r", Task: "a", Body: json.RawMessage(`{}`), Params: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	j, err := s.OpenJournal(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Put("k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if err := j.Put("k", json.RawMessage(`2`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvent(ctx, "r", json.RawMessage(`{"type":"start"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, "r", []State{Running}, Failed, nil, json.RawMessage(`{"message":"x"}`)); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.Run(ctx, "r")
	if err != nil || r.State != Failed || string(r.Error) != `{"message":"x"}` || r.Output != nil {
		t.Fatalf("Run = %+v, %v", r, err)
	}
	j, err = s.OpenJournal(ctx, "r")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, _ := j.Get("k"); !ok || string(v) != "2" {
		t.Errorf("journal = %s %v", v, ok)
	}
	if err := s.Transition(ctx, "r", []State{Running}, Done, nil, nil); !errors.Is(err, ErrState) {
		t.Errorf("transition from wrong state: %v", err)
	}
	events, err := s.Events(ctx, "", 0)
	if err != nil || len(events) != 1 || events[0].Task != "a" || events[0].Run != "r" {
		t.Errorf("events = %v, %v", events, err)
	}
	if seq, err := s.LastEventSeq(ctx); err != nil || seq != events[0].Seq {
		t.Errorf("last seq = %d, %v", seq, err)
	}
	if later, _ := s.Events(ctx, "r", events[0].Seq); len(later) != 0 {
		t.Errorf("events after last = %v", later)
	}
	if failed, _ := s.Runs(ctx, RunFilter{States: []State{Failed}}); len(failed) != 1 {
		t.Errorf("failed runs = %v", failed)
	}
	if running, _ := s.Runs(ctx, RunFilter{States: []State{Running}}); len(running) != 0 {
		t.Errorf("running runs = %v", running)
	}
}

func TestWatchedFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := open(t)
	a, b := Stamp{Size: 1, Modified: 10}, Stamp{Size: 2, Modified: 20}
	if err := s.ResetWatchedFiles(ctx, "t", map[string]Stamp{"a": a, "old": b}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetWatchedFiles(ctx, "other", map[string]Stamp{"x": a}); err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetWatchedFile(ctx, "t", "old"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWatchedRun(ctx, Run{ID: "r", Task: "t", Body: json.RawMessage(`{}`), Params: json.RawMessage(`{}`)}, "b", b); err != nil {
		t.Fatal(err)
	}
	// 実行を置けなければ、ファイルも済ませたことにしない
	if err := s.CreateWatchedRun(ctx, Run{ID: "r", Task: "t", Body: json.RawMessage(`{}`), Params: json.RawMessage(`{}`)}, "c", b); err == nil {
		t.Fatal("duplicate run id")
	}
	got, err := s.WatchedFiles(ctx, "t")
	if err != nil || !maps.Equal(got, map[string]Stamp{"a": a, "b": b}) {
		t.Fatalf("WatchedFiles = %v, %v", got, err)
	}
	if _, err := s.Run(ctx, "r"); err != nil {
		t.Fatal(err)
	}
	if err := s.ResetWatchedFiles(ctx, "t", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := s.WatchedFiles(ctx, "t"); err != nil || len(got) != 0 {
		t.Fatalf("after reset = %v, %v", got, err)
	}
	if got, err := s.WatchedFiles(ctx, "other"); err != nil || len(got) != 1 {
		t.Fatalf("other = %v, %v", got, err)
	}
}

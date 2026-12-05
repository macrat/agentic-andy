package coordinator

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/file"
	"github.com/macrat/agentic-andy/internal/ops/llm"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
	"github.com/macrat/agentic-andy/internal/store"
)

// 失敗した実行を調査係が調べ、コーディネーターがチャットで直すかを聞き、頼まれたら直した版を承認待ちの下書きにする。
func TestFailureIsInvestigatedAndFixedThroughChat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	broken := `{"scenario":{"steps":[{"id":"in","op":"file.read","args":{"path":"input.txt"}}],"output":{"$ref":"in"}}}`
	fixed := map[string]any{"scenario": map[string]any{
		"steps":  []any{map[string]any{"id": "in", "op": "file.write", "args": map[string]any{"path": "input.txt", "content": "x"}}},
		"output": "書きました",
	}}
	var runID string
	srv := httptest.NewServer(fakeai.AI{Converse: func(messages []fakeai.Message) fakeai.Reply {
		last := messages[len(messages)-1]
		if strings.HasPrefix(messages[0].Text, "あなたは Agentic Andy の調査係です") {
			if len(last.Results) > 0 {
				return fakeai.Reply{Text: "調べました"}
			}
			if !strings.Contains(last.Text, "input.txt") {
				t.Errorf("調査の材料にエラーがありません: %s", last.Text)
			}
			return call("report", map[string]any{"cause": "読むファイルがありません", "fix": "先にファイルを書くようにしました", "action": "edit", "proposal": fixed})
		}
		if len(last.Results) > 0 {
			return fakeai.Reply{Text: "直した版を下書きにしました。承認してください。"}
		}
		return call("apply_fix", map[string]any{"id": runID})
	}}.Handler())
	t.Cleanup(srv.Close)

	keyring := &secrets.Memory{}
	var coord *Coordinator
	ready := make(chan struct{})
	notified := make(chan error, 1)
	svc, err := service.Open(service.Options{
		Dir: t.TempDir(), TempDir: t.TempDir(), Secrets: keyring,
		Families:    []op.Family{file.Family, llm.Family},
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Investigate: investigate.Investigator{Secrets: keyring}.Run,
		OnInvestigated: func(ctx context.Context, v service.Investigation) {
			<-ready
			notified <- coord.Investigated(ctx, v)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	coord = New(svc, keyring)
	close(ready)
	settings, _ := json.Marshal(map[string]any{
		"model":     "fake/m",
		"providers": map[string]any{"fake": map[string]any{"type": "openai", "baseURL": srv.URL + "/v1"}},
	})
	if err := svc.PutSettings(ctx, map[string]json.RawMessage{"llm": settings}); err != nil {
		t.Fatal(err)
	}
	rev, err := svc.PutDraft(ctx, "copy", []byte(broken))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(ctx, "copy", rev.Version); err != nil {
		t.Fatal(err)
	}
	if runID, err = svc.Start(ctx, "copy", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-notified:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("調査の知らせが来ません")
	}

	messages, err := coord.Messages(ctx)
	if err != nil || len(messages) != 1 {
		t.Fatalf("Messages = %+v, %v", messages, err)
	}
	m := messages[0]
	if m.Role != llm.Assistant || !strings.Contains(m.Text, "読むファイルがありません") || !strings.Contains(m.Text, "「直して」") ||
		len(m.Refs) != 1 || m.Refs[0] != (Ref{Kind: KindRun, ID: runID}) {
		t.Errorf("知らせ = %+v", m)
	}
	if v, err := svc.Investigation(ctx, runID); err != nil || v.State != store.InvestigationDone || v.Action != investigate.Edit {
		t.Errorf("Investigation = %+v, %v", v, err)
	}

	got, err := coord.Send(ctx, "直して", nil)
	if err != nil {
		t.Fatal(err)
	}
	if refs := got[len(got)-1].Refs; len(refs) != 1 || refs[0] != (Ref{Kind: KindTask, ID: "copy"}) {
		t.Errorf("refs = %+v", refs)
	}
	task, err := svc.Task(ctx, "copy")
	if err != nil || task.Draft == nil || !strings.Contains(string(task.Draft.Scenario), "file.write") {
		t.Errorf("Task = %+v, %v", task, err)
	}
}

func TestInvestigationText(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		v    service.Investigation
		want []string
	}{
		{service.Investigation{Task: "a", State: store.InvestigationFailed, Error: "LLM がありません"}, []string{"タスク a が失敗しました", "調べられませんでした(LLM がありません)"}},
		{service.Investigation{Task: "a", State: store.InvestigationDone, Cause: "c", Fix: "f", Action: investigate.Retry}, []string{"原因: c\n\nf", "「動かし直して」"}},
		{service.Investigation{Task: "a", State: store.InvestigationDone, Cause: "c", Fix: "f", Action: investigate.Manual, RepeatOf: "r0"}, []string{"前と同じところで", "済んだら"}},
	} {
		text := investigationText(c.v)
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%+v: %q lacks %q", c.v, text, w)
			}
		}
	}
}

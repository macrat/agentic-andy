package coordinator

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/file"
	llmops "github.com/macrat/agentic-andy/internal/ops/llm"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

// setup は、converse で答えるダミーの LLM を既定のモデルにしたコーディネーターを作る。
func setup(t *testing.T, converse func([]fakeai.Message) fakeai.Reply) (*Coordinator, *service.Service) {
	t.Helper()
	srv := httptest.NewServer(fakeai.AI{Converse: converse}.Handler())
	t.Cleanup(srv.Close)
	svc, err := service.Open(service.Options{
		Dir:      t.TempDir(),
		TempDir:  t.TempDir(),
		Secrets:  &secrets.Memory{},
		Families: []op.Family{file.Family, llmops.Family},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	settings, _ := json.Marshal(map[string]any{
		"model":     "fake/m",
		"providers": map[string]any{"fake": map[string]any{"type": "openai", "baseURL": srv.URL + "/v1"}},
	})
	if err := svc.PutSettings(context.Background(), map[string]json.RawMessage{"llm": settings}); err != nil {
		t.Fatal(err)
	}
	return New(svc, &secrets.Memory{}), svc
}

func call(name string, input any) fakeai.Reply {
	b, _ := json.Marshal(input)
	return fakeai.Reply{Calls: []fakeai.Call{{Name: name, Input: b}}}
}

var validTask = map[string]any{
	"trigger": map[string]any{"schedule": "0 8 * * *"},
	"scenario": map[string]any{
		"steps": []any{map[string]any{"id": "save", "op": "file.write", "args": map[string]any{"path": "out.txt", "content": "おはよう"}}},
	},
}

// 頼みからタスクを作り、検証の誤りを LLM に返して直させ、通ったものを承認のカードとして見せる。承認はしない。
func TestSendDraftsTaskAndFixesErrors(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen [][]fakeai.Message
	c, svc := setup(t, func(messages []fakeai.Message) fakeai.Reply {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, messages)
		switch len(seen) {
		case 1:
			return call("put_task", map[string]any{"name": "greet", "task": map[string]any{
				"scenario": map[string]any{"steps": []any{map[string]any{"id": "save", "op": "file.nope", "args": map[string]any{}}}},
			}})
		case 2:
			return call("put_task", map[string]any{"name": "greet", "task": validTask})
		}
		return fakeai.Reply{Text: "毎朝 8 時に out.txt へ書くタスクを作りました。カードで確かめて承認してください。"}
	})
	ctx := context.Background()
	got, err := c.Send(ctx, "毎朝あいさつをファイルに書いて", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Message{
		{Role: "user", Text: "毎朝あいさつをファイルに書いて"},
		{Role: "assistant", Text: "毎朝 8 時に out.txt へ書くタスクを作りました。カードで確かめて承認してください。", Refs: []Ref{{Kind: "task", ID: "greet"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Send = %+v", got)
	}
	if stored, err := c.Messages(ctx); err != nil || !reflect.DeepEqual(stored, want) {
		t.Errorf("Messages = %+v, %v", stored, err)
	}
	if len(seen) != 3 {
		t.Fatalf("LLM を呼んだ回数 %d", len(seen))
	}
	if system := seen[0][0]; system.Role != "system" || !strings.Contains(system.Text, `"file.write"`) {
		t.Errorf("システムプロンプトにタスクの JSON Schema がありません")
	}
	if r := seen[1][len(seen[1])-1].Results; len(r) != 1 || !strings.Contains(r[0].Output, "/scenario/steps/0/op") {
		t.Errorf("誤りの位置を返していません: %+v", r)
	}
	if r := seen[2][len(seen[2])-1].Results; len(r) != 1 || !strings.Contains(r[0].Output, `"flows"`) {
		t.Errorf("データの流れを返していません: %+v", r)
	}
	task, err := svc.Task(ctx, "greet")
	if err != nil || task.Draft == nil || task.Current != nil {
		t.Errorf("Task = %+v, %v", task, err)
	}
}

// 会話は次の発言に引き継ぎ、添えたカードも LLM に伝える。秘密情報は入力欄を添えるだけ。
func TestSendKeepsHistoryAndRequestsSecret(t *testing.T) {
	t.Parallel()
	var last []fakeai.Message
	c, _ := setup(t, func(messages []fakeai.Message) fakeai.Reply {
		last = messages
		if len(messages[len(messages)-1].Results) == 0 {
			return call("request_secret", map[string]any{"origin": "https://Example.com/login", "name": "password"})
		}
		return fakeai.Reply{Text: "パスワードを入れてください"}
	})
	ctx := context.Background()
	if err := c.Post(ctx, "実行が失敗しました", []Ref{{Kind: "run", ID: "r1"}}); err != nil {
		t.Fatal(err)
	}
	got, err := c.Send(ctx, "ログインして", nil)
	if err != nil {
		t.Fatal(err)
	}
	if refs := got[2].Refs; !reflect.DeepEqual(refs, []Ref{{Kind: "secret", Origin: "https://example.com", Name: "password"}}) {
		t.Errorf("refs = %+v", refs)
	}
	// 知らせから始まる会話は、user の発言を前に足して渡す
	var texts []string
	for _, m := range last[1:3] {
		texts = append(texts, m.Role+":"+m.Text)
	}
	if want := []string{"user:(会話の始まり)", "assistant:実行が失敗しました\n\n(添えたカード: 実行 r1)"}; !reflect.DeepEqual(texts, want) {
		t.Errorf("history = %q", texts)
	}
}

// LLM が答えられなければ、利用者の発言も残さない(送り直せる)。
func TestSendFailureLeavesNoMessage(t *testing.T) {
	t.Parallel()
	c, svc := setup(t, nil)
	ctx := context.Background()
	if err := svc.PutSettings(ctx, map[string]json.RawMessage{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Send(ctx, "こんにちは", nil); err == nil || !strings.Contains(err.Error(), "既定のモデル") {
		t.Errorf("err = %v", err)
	}
	if got, err := c.Messages(ctx); err != nil || len(got) != 0 {
		t.Errorf("Messages = %+v, %v", got, err)
	}
	if _, err := c.Send(ctx, " ", nil); err == nil {
		t.Error("空の発言を受けました")
	}
	if _, err := c.Send(ctx, "x", []Ref{{Kind: "other"}}); err == nil {
		t.Error("知らないカードを受けました")
	}
}

// タスクを消すよう頼まれたら確認のカードを添えるだけで、消すのは利用者。
func TestDeleteTaskAsksForConfirmation(t *testing.T) {
	t.Parallel()
	c, svc := setup(t, func(messages []fakeai.Message) fakeai.Reply {
		if len(messages[len(messages)-1].Results) == 0 {
			return call("confirm_delete_task", map[string]any{"name": "greet"})
		}
		return fakeai.Reply{Text: "消してよければカードで確かめてください"}
	})
	ctx := context.Background()
	raw, _ := json.Marshal(validTask)
	rev, err := svc.PutDraft(ctx, "greet", raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(ctx, "greet", rev.Version); err != nil {
		t.Fatal(err)
	}
	got, err := c.Send(ctx, "greet を消して", nil)
	if err != nil {
		t.Fatal(err)
	}
	if refs := got[1].Refs; !reflect.DeepEqual(refs, []Ref{{Kind: KindDeletion, ID: "greet"}}) {
		t.Errorf("refs = %+v", refs)
	}
	if _, err := svc.Task(ctx, "greet"); err != nil {
		t.Errorf("確かめる前に消えました: %v", err)
	}
}

// 自動の起動で終わった実行の報告は、実行のカードを添えた発言にする。
func TestReport(t *testing.T) {
	t.Parallel()
	raw, err := Report(service.RunSummary{ID: "r1", Task: "greet"})
	if err != nil {
		t.Fatal(err)
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if want := (Message{Role: "assistant", Text: "タスク greet が終わりました。", Refs: []Ref{{Kind: KindRun, ID: "r1"}}}); !reflect.DeepEqual(m, want) {
		t.Errorf("Report = %+v", m)
	}
}

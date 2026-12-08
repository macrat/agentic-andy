package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/fakeai"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secret"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/macrat/agentic-andy/internal/testutil"
)

type env struct {
	t    *testing.T
	dir  string
	keys *secret.Memory
	llm  *fakeai.OpenAI
	url  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ai := fakeai.NewOpenAI()
	srv := httptest.NewServer(ai)
	t.Cleanup(srv.Close)
	return &env{t: t, dir: t.TempDir(), keys: &secret.Memory{}, llm: ai, url: srv.URL + "/v1"}
}

func (e *env) open() *App {
	e.t.Helper()
	a, err := Open(Options{DataDir: e.dir, Secrets: e.keys})
	if err != nil {
		e.t.Fatal(err)
	}
	s, _ := a.Settings()
	if len(s.Connections) == 0 {
		s.Connections = []engine.Connection{{Name: "fake", Provider: "openai-compatible", BaseURL: e.url}}
		s.Coordinator = "fake/fake-model"
		if err := a.SaveSettings(s); err != nil {
			e.t.Fatal(err)
		}
	}
	if err := a.Start(); err != nil {
		e.t.Fatal(err)
	}
	return a
}

func openApp(t *testing.T) (*App, *env) {
	e := newEnv(t)
	a := e.open()
	t.Cleanup(func() { a.Close() })
	return a, e
}

func spec(steps string) TaskSpec {
	return TaskSpec{Title: "テスト", Description: "説明", Scenario: json.RawMessage(`{"steps": ` + steps + `}`), Triggers: []Trigger{}}
}

func waitRun(t *testing.T, a *App, id string, statuses ...string) *store.Run {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r, err := a.db.Run(id)
		if err != nil {
			t.Fatal(err)
		}
		// 終わった実行は手放す(後片付けを終える)まで、そのほかは動いていなくなるまで待つ。
		ar := a.activeFor(id, false)
		settled := ar == nil || (!r.Ended() && !ar.running())
		if settled && slices.Contains(statuses, r.Status) {
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	r, _ := a.db.Run(id)
	t.Fatalf("実行が %v になりません: %+v", statuses, r)
	return nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(what)
}

const storeSteps = `[{"id": "s", "op": "store.set", "args": {"key": "k"}, "with": {"value": "1"}}]`
const artifactSteps = `[{"id": "s", "op": "store.set", "args": {"key": "k"}, "with": {"value": "1"}},
	{"id": "a", "op": "artifact.save", "args": {"name": "x.txt"}, "with": {"content": "\"hi\""}}]`

func TestApprovalOfAIChanges(t *testing.T) {
	a, _ := openApp(t)
	res, err := a.SaveTask(AuthorAI, "", spec(storeSteps))
	if err != nil {
		t.Fatal(err)
	}
	if res.Approval == "" || res.Task.ActiveVersion != 0 {
		t.Fatal("AI が登録したタスクは承認を待つ")
	}
	if _, err := a.StartTask(res.Task.ID, RunTrigger{}, ""); err == nil {
		t.Fatal("承認前のタスクを実行できてしまう")
	}
	if err := a.Decide(res.Approval, DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(res.Approval, DecisionApprove, nil); err == nil {
		t.Fatal("同じ承認を二度決められる")
	}
	// 読むもの・送るものが変わらない変更はそのまま有効になる。
	same := spec(`[{"id": "s2", "op": "store.set", "args": {"key": "k2"}, "with": {"value": "2"}}]`)
	res2, err := a.SaveTask(AuthorAI, res.Task.ID, same)
	if err != nil || res2.Approval != "" || res2.Task.ActiveVersion != 2 {
		t.Fatalf("送るものが同じ変更が承認を待つ: %+v %v", res2, err)
	}
	// 送り先が増える変更は承認を待ち、それまでは前のバージョンが動く。
	res3, err := a.SaveTask(AuthorAI, res.Task.ID, spec(artifactSteps))
	if err != nil || res3.Approval == "" || res3.Task.ActiveVersion != 2 {
		t.Fatalf("送り先が増える変更が承認なしで有効になる: %+v %v", res3, err)
	}
	view, _ := a.ApprovalView(res3.Approval)
	if view.Previous == nil || view.Version == nil || view.Version.Version.Version != 3 {
		t.Fatalf("承認カードに前のバージョンとの違いが出せない: %+v", view)
	}
	// 人が直したものは承認を待たず、承認待ちは取り下げる。
	res4, err := a.SaveTask(AuthorHuman, res.Task.ID, spec(artifactSteps))
	if err != nil || res4.Approval != "" || res4.Task.ActiveVersion != 4 {
		t.Fatalf("人の変更が承認を待つ: %+v %v", res4, err)
	}
	if err := a.Decide(res3.Approval, DecisionApprove, nil); err == nil {
		t.Fatal("取り下げた承認を決められる")
	}
	if v, _ := a.ApprovalView(res3.Approval); v.Status != store.ApprovalSuperseded {
		t.Fatalf("取り下げた承認の状態: %s", v.Status)
	}
	// AI の削除と無効化は承認を待つ。
	ap, err := a.DeleteTask(AuthorAI, res.Task.ID)
	if err != nil || ap == "" {
		t.Fatal("AI の削除が承認を待たない", err)
	}
	if ap2, _ := a.SetEnabled(AuthorAI, res.Task.ID, false); ap2 == "" {
		t.Fatal("AI の無効化が承認を待たない")
	}
	if err := a.Decide(ap, DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Task(res.Task.ID); err != store.ErrNotFound {
		t.Fatal("承認しても消えない")
	}
}

func TestRunTaskAndCleanup(t *testing.T) {
	a, e := openApp(t)
	res, err := a.SaveTask(AuthorHuman, "", spec(artifactSteps))
	if err != nil {
		t.Fatal(err)
	}
	run, err := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	if err != nil {
		t.Fatal(err)
	}
	r := waitRun(t, a, run.ID, store.RunSucceeded)
	if r.WorkDir != filepath.Join(e.dir, "runs", run.ID) {
		t.Fatal("作業フォルダがデータフォルダにない", r.WorkDir)
	}
	if _, err := os.Stat(r.WorkDir); !os.IsNotExist(err) {
		t.Fatal("作業フォルダが残っている")
	}
	if b, err := a.db.ArtifactRead("x.txt"); err != nil || string(b) != "hi" {
		t.Fatal(string(b), err)
	}
	v, _ := a.TaskView(res.Task.ID)
	if v.LastRun == nil || v.LastRun.Status != store.RunSucceeded {
		t.Fatal(v.LastRun)
	}

	// 片付けは、消しそこねた終わった実行と、記録のない作業フォルダを消し、待っている実行と始めている途中のものは残す。
	wait, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "w", "op": "time.sleep", "args": {"seconds": 3600}}]`))
	if err != nil {
		t.Fatal(err)
	}
	waiting, _ := a.StartTask(wait.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, waiting.ID, store.RunWaiting)
	oldOrphan, newOrphan := filepath.Join(e.dir, "runs", "r-old"), filepath.Join(e.dir, "runs", "r-new")
	for _, d := range []string{r.WorkDir, oldOrphan, newOrphan} {
		if err := os.MkdirAll(filepath.Join(d, "sub"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a.mu.Lock()
	a.starting["r-new"] = true // 始めている途中
	a.mu.Unlock()
	if err := a.Cleanup(); err != nil {
		t.Fatal(err)
	}
	for d, want := range map[string]bool{r.WorkDir: false, oldOrphan: false, newOrphan: true, a.workDir(waiting.ID): true} {
		if _, err := os.Stat(d); (err == nil) != want {
			t.Errorf("%s: 残っているか %v、残すべきか %v", d, err == nil, want)
		}
	}
}

func TestFailureInvestigationFixAndResume(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: "調べました"})
	e.llm.Push(fakeai.Reply{Text: `{"cause": "式のエラー", "confidence": "高", "fix": "fail を消す"}`})
	e.llm.Push(fakeai.Reply{Text: "ステップ b の fail が原因です。fail を消せば直ります。直しますか?"})
	steps := `[{"id": "a", "op": "store.set", "args": {"key": "a"}, "with": {"value": "1"}},
		{"id": "b", "fail": "\"だめ\""},
		{"id": "c", "op": "store.set", "args": {"key": "c"}, "with": {"value": "1"}}]`
	res, err := a.SaveTask(AuthorHuman, "", spec(steps))
	if err != nil {
		t.Fatal(err)
	}
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunFailed)
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == "failure"
	})
	// 調査の結果はコーディネーターに伝わり、コーディネーターが直し方を添えて聞いたあとに失敗カードが出る。
	msgs, _ := a.db.Chat(0, 10)
	if ask := msgs[len(msgs)-2]; ask.CardKind != "" || !strings.Contains(ask.Text, "直しますか") {
		t.Fatalf("失敗カードの前の発言: %+v", ask)
	}
	reqs := e.llm.Requests()
	if !strings.Contains(string(reqs[len(reqs)-1]), "fail を消す") {
		t.Fatalf("コーディネーターに調査の結果が伝わっていない: %s", reqs[len(reqs)-1])
	}
	r, _ := a.db.Run(run.ID)
	var inv Investigation
	json.Unmarshal(r.Investigation, &inv)
	if inv.Cause != "式のエラー" || inv.Confidence != "高" {
		t.Fatalf("調査の結果: %s", r.Investigation)
	}
	// 「修正」はコーディネーターに直させる。ここでは AI の代わりに直す。
	e.llm.Push(fakeai.Reply{Text: ""})
	if err := a.DecideFailure(run.ID, FailureFix); err != nil {
		t.Fatal(err)
	}
	fixed := strings.Replace(steps, `{"id": "b", "fail": "\"だめ\""}`, `{"id": "b", "set": {"x": "1"}}`, 1)
	if _, err := a.SaveTask(AuthorAI, res.Task.ID, spec(fixed)); err != nil {
		t.Fatal(err)
	}
	r = waitRun(t, a, run.ID, store.RunSucceeded)
	if r.Version != 2 {
		t.Fatalf("直したバージョンで続いていない: %d", r.Version)
	}
	ev, _ := a.db.Events(run.ID, 0)
	n := 0
	for _, x := range ev {
		if x.Kind == "op" && x.Step == "a" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("止まる前のステップをやり直している: %d 回", n)
	}
}

func TestCoordinatorAddsTaskWithApproval(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "1", Name: "load_tools", Args: json.RawMessage(`{"names": ["add_task"]}`)}}})
	args, _ := json.Marshal(map[string]any{"title": "毎朝", "description": "d", "scenario": json.RawMessage(`{"steps": ` + storeSteps + `}`),
		"triggers": []Trigger{{Type: TriggerSchedule, Cron: "0 9 * * *"}}})
	e.llm.Push(fakeai.Reply{ToolCalls: []llm.ToolCall{{ID: "2", Name: "add_task", Args: args}}})
	e.llm.Push(fakeai.Reply{Text: "登録しました。承認をお願いします。"})
	if err := a.Chat("毎朝 9 時に記録して", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "コーディネーターが答えない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) == 3
	})
	msgs, _ := a.db.Chat(0, 10)
	if msgs[1].CardKind != "approval" || msgs[2].Text != "登録しました。承認をお願いします。" {
		t.Fatalf("%+v %+v", msgs[1], msgs[2])
	}
	tasks, _ := a.TaskRows()
	if len(tasks) != 1 || !tasks[0].Pending || tasks[0].NextRun != nil {
		t.Fatal("承認待ちのタスクに次の実行がある", tasks)
	}
	if h, _ := a.db.History(); len(h) != 6 {
		t.Fatalf("会話の記録 %d", len(h))
	}
}

func TestOneShotApproval(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: ""})
	raw := json.RawMessage(`{"steps": ` + storeSteps + `, "output": "1"}`)
	msg, err := a.requestOneShot(raw, "試す")
	if err != nil || !strings.Contains(msg, "承認カード") {
		t.Fatal(msg, err)
	}
	if _, err := a.tryOneShot(t.Context(), raw, "試す"); err == nil {
		t.Fatal("調査セッションが承認の要る単発実行をできる")
	}
	chat := json.RawMessage(`{"steps": [{"id": "c", "op": "chat.send", "args": {"text": "入力してください"}}]}`)
	if _, err := a.tryOneShot(t.Context(), chat, "試す"); !errors.Is(err, errRefused) {
		t.Fatal("調査セッションがチャットに送れる", err)
	}
	msgs, _ := a.db.Chat(0, 10)
	if err := a.Decide(msgs[len(msgs)-1].CardRef, DecisionAlways, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "単発実行が終わらない", func() bool { v, _, _ := a.db.StoreGet("k"); return v != nil })
	// 「常に承認」したオリジンだけなら、次からは承認なしで動く。
	if msg, err := a.requestOneShot(raw, "試す"); err != nil || !strings.Contains(msg, "始めました") {
		t.Fatal(msg, err)
	}
	// 外とつながらないものは承認なしで動く。
	// 調査セッションは、承認の要らないものを終わるまで待って結果を受け取る。
	if msg, err := a.tryOneShot(t.Context(), json.RawMessage(`{"steps": [], "output": "1"}`), "試す"); err != nil || !strings.Contains(msg, "出力: 1") {
		t.Fatal(msg, err)
	}
}

func TestWaitSurvivesRestart(t *testing.T) {
	e := newEnv(t)
	a := e.open()
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "w", "op": "time.sleep", "args": {"seconds": 1}},
		{"id": "s", "op": "store.set", "args": {"key": "k"}, "with": {"value": "1"}}]`))
	if err != nil {
		t.Fatal(err)
	}
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunWaiting)
	a.Close()
	a = e.open()
	defer a.Close()
	waitRun(t, a, run.ID, store.RunSucceeded)
}

// 調査の単発実行は、待機したら中止して断り、アプリを閉じたときに動いていたものは次に起動しても続けない。
func TestProbeDoesNotWaitOrResume(t *testing.T) {
	e := newEnv(t)
	a := e.open()
	if _, err := a.tryOneShot(t.Context(), json.RawMessage(`{"steps": [{"id": "w", "op": "time.sleep", "args": {"seconds": 60}}]}`), "試す"); !errors.Is(err, errProbeWaits) {
		t.Fatal(err)
	}
	runs, err := a.db.Runs("", 10)
	if err != nil || len(runs) != 1 || runs[0].Status != store.RunCanceled {
		t.Fatal(runs, err)
	}
	a.Close()

	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	run := &store.Run{ID: "r1", Scenario: json.RawMessage(`{"steps": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": 1}}]}`),
		Trigger: mustJSON(RunTrigger{Type: TriggerProbe}), Status: store.RunRunning}
	if err := db.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	db.Close()
	a = e.open()
	defer a.Close()
	if r := waitRun(t, a, "r1", store.RunCanceled); r.Status != store.RunCanceled {
		t.Fatal(r.Status)
	}
	if v, _, _ := a.db.StoreGet("k"); v != nil {
		t.Fatal("調査の実行が続きました", v)
	}
}

// 調べ終える前に終了した失敗と、調べた結果を読めない失敗は、次に起動したときに調べ直して失敗カードを出す。
func TestFailureIsInvestigatedAfterRestart(t *testing.T) {
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprint(broken), func(t *testing.T) { testFailureIsInvestigatedAfterRestart(t, broken) })
	}
}

func testFailureIsInvestigatedAfterRestart(t *testing.T, broken bool) {
	e := newEnv(t)
	a := e.open()
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "fail": "\"だめ\""}]`))
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	run := &store.Run{ID: "r1", TaskID: res.Task.ID, Version: 1, Scenario: json.RawMessage(`{"steps": []}`), Trigger: json.RawMessage(`{}`), Status: store.RunRunning}
	if err := db.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	run.Status, run.ErrorStep, run.Error = store.RunFailed, "b", "だめ"
	if err := db.UpdateRun(run); err != nil {
		t.Fatal(err)
	}
	if broken {
		if _, err := db.SetInvestigation(run, "読めない"); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	e.llm.Push(fakeai.Reply{Text: "調べました"})
	e.llm.Push(fakeai.Reply{Text: `{"cause": "式のエラー", "confidence": "高", "fix": "fail を消す"}`})
	e.llm.Push(fakeai.Reply{Text: "直しますか?"})
	a = e.open()
	defer a.Close()
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == "failure" && msgs[len(msgs)-1].CardRef == "r1"
	})
}

func TestFolderTrigger(t *testing.T) {
	a, _ := openApp(t)
	folder := t.TempDir()
	sp := spec(`[{"id": "r", "op": "file.read", "with": {"path": "$trigger.file // \"\""}, "as": "x"},
		{"id": "s", "op": "store.set", "args": {"key": "got"}, "with": {"value": "$x"}}]`)
	for _, bad := range []string{"[*.txt", "a*[", "report*[", "*.pdf*[a-"} {
		sp.Triggers = []Trigger{{Type: TriggerFolder, Folder: folder, Pattern: bad}}
		if _, err := a.SaveTask(AuthorHuman, "", sp); err == nil || !strings.Contains(err.Error(), "パターン") {
			t.Fatalf("読めないパターン %s を通します: %v", bad, err)
		}
	}
	if err := checkPattern("[*]x*.pdf"); err != nil {
		t.Fatal("[ ] の中の * で区切る", err)
	}
	sp.Triggers = []Trigger{{Type: TriggerFolder, Folder: folder, Pattern: "sub/*.txt"}}
	if _, err := a.SaveTask(AuthorHuman, "", sp); err == nil || !strings.Contains(err.Error(), "は書けません") {
		t.Fatalf("フォルダを含むパターンを通します: %v", err)
	}
	// 大文字と小文字は区別しない。同じフォルダをパターンごとのトリガーで見る。
	sp.Triggers = []Trigger{{Type: TriggerFolder, Folder: folder, Pattern: "*.TXT"}, {Type: TriggerFolder, Folder: folder, Pattern: "*.md"}}
	res, err := a.SaveTask(AuthorHuman, "", sp)
	if err != nil {
		t.Fatal(err)
	}
	var rep struct{ Reads []struct{ Source string } }
	json.Unmarshal(mustTaskReport(t, a, res.Task.ID), &rep)
	found := false
	for _, r := range rep.Reads {
		found = found || r.Source == scenario.SrcFolder(filepath.Join(folder, "*.TXT"))
	}
	if !found {
		t.Fatal("監視フォルダを読むことが承認の情報に出ない", rep)
	}
	// AI がパターンを広げる変更は、受け取るファイルが変わるので承認を待つ。
	wider := sp
	wider.Triggers = []Trigger{{Type: TriggerFolder, Folder: folder}, {Type: TriggerFolder, Folder: folder, Pattern: "*.md"}}
	if r, err := a.SaveTask(AuthorAI, res.Task.ID, wider); err != nil || r.Approval == "" {
		t.Fatalf("パターンを広げる変更が承認を待たない: %+v %v", r, err)
	}
	p := filepath.Join(folder, "a.txt")
	os.WriteFile(p, []byte("hello"), 0o600)
	other := filepath.Join(folder, "a.pdf") // パターンに当てはまらないファイルは渡さない
	os.WriteFile(other, []byte("pdf"), 0o600)
	old := time.Now().Add(-time.Minute)
	os.Chtimes(p, old, old)
	os.Chtimes(other, old, old)
	fs, tr := newFolderScan(), newTroubles()
	scan := func() {
		fs.round()
		a.tick(time.Now(), time.Now(), fs, tr)
		tr.sweep()
		fs.troubles.sweep()
	}
	scan() // 1 回目は大きさを覚えるだけ
	scan()
	scan() // 同じファイルは二度渡さない
	waitFor(t, "監視フォルダのファイルが渡らない", func() bool { v, _, _ := a.db.StoreGet("got"); return v == "hello" })
	runs, _ := a.db.Runs(res.Task.ID, 10)
	if len(runs) != 1 {
		t.Fatalf("実行の数 %d", len(runs))
	}

	// 起動できなかったファイルは知らせて、処理済みにしない。次に起動したときにもう一度渡す。
	b := filepath.Join(folder, "b.txt")
	os.WriteFile(b, []byte("second"), 0o600)
	os.Chtimes(b, old, old)
	runsDir := filepath.Join(a.dir, "runs")
	if err := os.RemoveAll(runsDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runsDir, nil, 0o600); err != nil { // 作業フォルダを作れない
		t.Fatal(err)
	}
	scan()
	scan()
	scan()
	if err := os.Remove(runsDir); err != nil {
		t.Fatal(err)
	}
	if !chatContains(t, a, "b.txt で起動できませんでした") {
		t.Fatal("起動できなかったことを知らせない")
	}
	fs, tr = newFolderScan(), newTroubles() // 起動し直した
	scan()
	scan()
	waitFor(t, "起動できなかったファイルをもう一度渡さない", func() bool { v, _, _ := a.db.StoreGet("got"); return v == "second" })

	// 監視フォルダが読めなくなると、監視できないことを一度だけ知らせる。
	os.RemoveAll(folder)
	scan()
	scan()
	n := 0
	msgs, _ := a.db.Chat(0, 100)
	for _, m := range msgs {
		if strings.Contains(m.Text, "監視フォルダ "+folder+" を読めない") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("読めない監視フォルダの知らせが %d 回", n)
	}
}

func chatContains(t *testing.T, a *App, text string) bool {
	t.Helper()
	msgs, err := a.db.Chat(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

func mustTaskReport(t *testing.T, a *App, id string) json.RawMessage {
	v, err := a.TaskView(id)
	if err != nil {
		t.Fatal(err)
	}
	return v.Active.Version.Report
}

func TestExportImport(t *testing.T) {
	a, _ := openApp(t)
	res, _ := a.SaveTask(AuthorHuman, "", spec(storeSteps))
	_, b, err := a.Export(res.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	imp, err := a.Import(b)
	if err != nil || imp.Approval == "" {
		t.Fatal("インポートしたタスクが承認を待たない", err)
	}
	if _, err := a.Import([]byte(`{"title": "x"}`)); err == nil {
		t.Fatal("知らない形式を取り込める")
	}
}

func TestSecretsAreNotReadable(t *testing.T) {
	a, e := openApp(t)
	if err := a.SetSecret("https://example.com", "password", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSecret("https://example.com/path", "x", "v"); err == nil {
		t.Fatal("オリジンでないものを受け付ける")
	}
	list, _ := a.db.Secrets()
	b, _ := json.Marshal(list)
	if strings.Contains(string(b), "s3cret") {
		t.Fatal("一覧に値が出る")
	}
	if v, _ := e.keys.Get(secret.Account("https://example.com", "password")); v != "s3cret" {
		t.Fatal("キーチェーンに入っていない")
	}
	if err := a.DeleteSecret("https://example.com", "password"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.keys.Get(secret.Account("https://example.com", "password")); err == nil {
		t.Fatal("キーチェーンに残っている")
	}
}

func TestSaveSettingsKeepsPause(t *testing.T) {
	a, _ := openApp(t)
	s, _ := a.Settings()
	if err := a.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	// 一時停止する前に開いた設定を保存しても、一時停止は戻らない。
	if err := a.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	if p, _ := a.Paused(); !p {
		t.Fatal("設定の保存で一時停止が外れる")
	}
}

func callTool(t *testing.T, tools []*agent.Tool, name string, args any) (string, error) {
	t.Helper()
	for _, tl := range tools {
		if tl.Name == name {
			b, _ := json.Marshal(args)
			return tl.Run(context.Background(), b)
		}
	}
	t.Fatalf("ツール %s がない", name)
	return "", nil
}

// コーディネーターと調査セッションのツールは同じで、調査セッションは承認が要る操作だけを断る。
func TestInvestigatorRefusesApprovalsAndTaskChanges(t *testing.T) {
	a, _ := openApp(t)
	names := func(ts []*agent.Tool) []string {
		var out []string
		for _, tl := range ts {
			out = append(out, tl.Name)
		}
		return out
	}
	want := []string{"search_operations", "read_operation", "list_tasks", "get_task", "add_task", "update_task", "delete_task",
		"set_task_enabled", "list_runs", "get_run_log", "run_scenario", "cancel_run", "resume_run", "list_models", "list_secrets", "request_secret"}
	inv := a.tools(roleInvestigator)
	if got := names(a.tools(roleCoordinator)); !slices.Equal(got, want) || !slices.Equal(names(inv), want) {
		t.Fatalf("ツール: %v", got)
	}

	sp := spec(`[{"id": "a", "op": "store.set", "args": {"key": "a"}, "with": {"value": "1"}}]`)
	res, err := a.SaveTask(AuthorHuman, "", sp)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Task.ID
	refused := func(name string, args any) {
		t.Helper()
		if _, err := callTool(t, inv, name, args); !errors.Is(err, errRefused) {
			t.Fatalf("%s を断らない: %v", name, err)
		}
	}
	refused("add_task", sp)
	refused("delete_task", map[string]any{"id": id})
	refused("set_task_enabled", map[string]any{"id": id, "enabled": false})
	refused("set_task_enabled", map[string]any{"id": id, "enabled": true})
	same := spec(`[{"id": "a", "op": "store.set", "args": {"key": "a"}, "with": {"value": "2"}}]`)
	refused("update_task", UpdateTaskArgs{ID: id, TaskSpec: same})
	refused("cancel_run", map[string]any{"run_id": "r"})
	refused("resume_run", map[string]any{"run_id": "r"})
	refused("request_secret", map[string]any{"origin": "https://example.com", "name": "pw", "reason": "ログイン"})
	if v, _ := a.TaskView(id); v.Pending != nil || v.ActiveVersion != 1 || !v.Enabled {
		t.Fatalf("断った変更が残っている: %+v", v)
	}
}

// 単発実行の承認カードで直したシナリオは、直したもので動く。「常に承認」は直したものの相手を覚える。
func TestOneShotApprovalWithEditedScenario(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: ""})
	raw := json.RawMessage(`{"steps": [{"id": "s", "op": "store.set", "args": {"key": "k", "value": "AI"}}]}`)
	if _, err := a.requestOneShot(raw, "試す"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := a.db.Chat(0, 10)
	id := msgs[len(msgs)-1].CardRef
	if err := a.Decide(id, DecisionOnce, json.RawMessage(`{"steps": [{"id": "s", "op": "nope"}]}`)); err == nil {
		t.Fatal("エラーのあるシナリオで承認できる")
	}
	edited := json.RawMessage(`{"steps": [{"id": "s", "op": "artifact.save", "args": {"name": "x", "content": "人"}}]}`)
	if err := a.Decide(id, DecisionAlways, edited); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "直したシナリオで動かない", func() bool { b, _ := a.db.ArtifactRead("x"); return string(b) == "人" })
	if v, _, _ := a.db.StoreGet("k"); v != nil {
		t.Fatal("直す前のシナリオで動いた")
	}
	if always, _ := a.db.AlwaysApproved(); !slices.Equal(always, []string{"artifact"}) {
		t.Fatalf("常に承認した相手: %v", always)
	}
	// カードには、承認して実行したシナリオとそのデータの流れが残る。
	v, err := a.ApprovalView(id)
	var shown oneShotPayload
	if err != nil || json.Unmarshal(v.OneShot, &shown) != nil || !strings.Contains(string(shown.Scenario), "artifact.save") || !strings.Contains(string(shown.Report), "artifact") {
		t.Fatalf("承認カード: %s %v", v.OneShot, err)
	}
}

// 「修正」を選んだときにタスクがもう直っていれば、そのバージョンですぐ続ける。
func TestFixResumesAtOnceIfAlreadyFixed(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: "調べました"})
	e.llm.Push(fakeai.Reply{Text: `{"cause": "式のエラー", "confidence": "高", "fix": "fail を消す"}`})
	e.llm.Push(fakeai.Reply{Text: "直しますか?"})
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "fail": "\"だめ\""}]`))
	if err != nil {
		t.Fatal(err)
	}
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunFailed)
	if _, err := a.SaveTask(AuthorAI, res.Task.ID, spec(`[{"id": "b", "set": {"x": "1"}}]`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == "failure"
	})
	if err := a.DecideFailure(run.ID, FailureFix); err != nil {
		t.Fatal(err)
	}
	if r := waitRun(t, a, run.ID, store.RunSucceeded); r.Version != 2 {
		t.Fatalf("直したバージョンで続いていない: %d", r.Version)
	}
}

// 「修正」を選んだときに直したバージョンが承認を待っていれば、コーディネーターにもう一度直させない(承認を待つ)。
func TestFixWaitsForPendingFixedVersion(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: "調べました"})
	e.llm.Push(fakeai.Reply{Text: `{"cause": "式のエラー", "confidence": "高", "fix": "fail を消す"}`})
	e.llm.Push(fakeai.Reply{Text: "直しますか?"})
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "fail": "\"だめ\""}]`))
	if err != nil {
		t.Fatal(err)
	}
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunFailed)
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == "failure"
	})
	fixed, err := a.SaveTask(AuthorAI, res.Task.ID, spec(`[{"id": "b", "op": "browser.open", "args": {"url": "https://example.com/"}}]`))
	if err != nil || fixed.Approval == "" {
		t.Fatalf("直したバージョンが承認を待たない: %+v %v", fixed, err)
	}
	asked := len(e.llm.Requests())
	if err := a.DecideFailure(run.ID, FailureFix); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := len(e.llm.Requests()); n != asked {
		t.Fatalf("承認を待つ直したバージョンがあるのに、コーディネーターにまた直させました(%d 回問い合わせ)", n-asked)
	}
	if v, _ := a.ApprovalView(fixed.Approval); v.Status != store.ApprovalPending {
		t.Fatalf("承認カード: %s", v.Status)
	}
	// 直したバージョンをキャンセルしたら、コーディネーターに直す依頼を伝え直す。
	e.llm.Push(fakeai.Reply{Text: "直します"})
	if err := a.Decide(fixed.Approval, DecisionCancel, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "直す依頼を伝え直さない", func() bool {
		reqs := e.llm.Requests()
		return len(reqs) > asked && strings.Contains(string(reqs[len(reqs)-1]), "修正")
	})
}

// 調べ終えたが失敗カードを出す前に終了した失敗は、次に起動したときに調べ直さずに伝え直す。
func TestInvestigatedFailureIsReportedAfterRestart(t *testing.T) {
	e := newEnv(t)
	a := e.open()
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "fail": "\"だめ\""}]`))
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	run := &store.Run{ID: "r1", TaskID: res.Task.ID, Version: 1, Scenario: json.RawMessage(`{"steps": []}`), Trigger: json.RawMessage(`{}`), Status: store.RunRunning}
	if err := db.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	run.Status, run.ErrorStep, run.Error = store.RunFailed, "b", "だめ"
	if err := db.UpdateRun(run); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.SetInvestigation(run, Investigation{Cause: "式のエラー", Confidence: "高", Fix: "fail を消す"}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	db.Close()
	e.llm.Push(fakeai.Reply{Text: "直しますか?"})
	a = e.open()
	defer a.Close()
	waitFor(t, "失敗カードが出ない", func() bool {
		msgs, _ := a.db.Chat(0, 10)
		return len(msgs) > 0 && msgs[len(msgs)-1].CardKind == store.CardFailure && msgs[len(msgs)-1].CardRef == "r1"
	})
	if reqs := e.llm.Requests(); len(reqs) != 1 || !strings.Contains(string(reqs[0]), "fail を消す") {
		t.Fatalf("調べ直したか、コーディネーターに伝わっていない: %d 回", len(reqs))
	}
}

// 「修正」を選んだまま終了した実行は、次に起動したときに直す依頼をコーディネーターに伝え直す。
func TestFixRequestIsSentAgainAfterRestart(t *testing.T) {
	e := newEnv(t)
	a := e.open()
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "fail": "\"だめ\""}]`))
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	run := &store.Run{ID: "r1", TaskID: res.Task.ID, Version: 1, Scenario: json.RawMessage(`{"steps": []}`), Trigger: json.RawMessage(`{}`), Status: store.RunRunning}
	if err := db.CreateRun(run); err != nil {
		t.Fatal(err)
	}
	run.Status, run.ErrorStep, run.Error, run.Decision = store.RunFailed, "b", "だめ", FailureFix
	if err := db.UpdateRun(run); err != nil {
		t.Fatal(err)
	}
	db.Close()
	e.llm.Push(fakeai.Reply{Text: "直します"})
	a = e.open()
	defer a.Close()
	waitFor(t, "直す依頼が伝わらない", func() bool {
		reqs := e.llm.Requests()
		return len(reqs) == 1 && strings.Contains(string(reqs[0]), "r1")
	})
}

// 前のバージョンの設定を読めなくても起動し、勝手に動かさないよう一時停止にして知らせる。
func TestUnreadableOldSettingsPause(t *testing.T) {
	e := newEnv(t)
	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(settingsKey, "壊れた設定"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	a, err := Open(Options{DataDir: e.dir, Secrets: e.keys})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if p, err := a.Paused(); err != nil || !p {
		t.Fatalf("一時停止にしない: %v %v", p, err)
	}
	if len(a.Alerts()) != 1 {
		t.Fatalf("知らせない: %v", a.Alerts())
	}
}

// シナリオからチャット画面にメッセージを送れる。チャット画面はアプリの中なので、送り先にならず承認も要らない。
func TestScenarioPostsToChat(t *testing.T) {
	a, _ := openApp(t)
	chat := `[{"id": "c", "op": "chat.send", "with": {"text": "\"3 件送りました\""}}]`
	_, rep := a.Check(json.RawMessage(`{"steps": `+chat+`}`), nil)
	if ds := testutil.Dests(rep); len(ds) != 0 {
		t.Fatalf("送り先: %v", ds)
	}
	if msg, err := a.requestOneShot(json.RawMessage(`{"steps": `+chat+`}`), "報告"); err != nil || !strings.HasPrefix(msg, "実行 ") {
		t.Fatalf("承認なしで始まらない: %q %v", msg, err)
	}
	res, err := a.SaveTask(AuthorHuman, "", spec(chat))
	if err != nil {
		t.Fatal(err)
	}
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunSucceeded)
	msgs, _ := a.db.Chat(0, 10)
	if !slices.ContainsFunc(msgs, func(m *store.ChatMessage) bool {
		return m.Role == "coordinator" && strings.Contains(m.Text, "タスク「テスト」") && strings.Contains(m.Text, "3 件送りました")
	}) {
		t.Fatalf("チャットのメッセージ: %+v", msgs)
	}
}

// モデルの一覧は、LLM の接続先ごとに接続先へ問い合わせた、llm.chat の model に書ける名前。
// Jev の接続先と、一覧の API がない接続先のモデルは含めない。つながらない接続先は、ほかの接続先の一覧と一緒にエラーを返す。
func TestModels(t *testing.T) {
	a, e := openApp(t)
	e.llm.Answer("summary-large", func(fakeai.Request) fakeai.Reply { return fakeai.Reply{} })
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	// 一覧の API はないが、答えを作る API はある(空の要求には 400 を返す)接続先と、URL をまちがえた接続先。
	nolist := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chat/completions" {
			http.Error(w, `{"error": {"message": "messages is required"}}`, http.StatusBadRequest)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(nolist.Close)
	wrong := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(wrong.Close)
	s, _ := a.Settings()
	s.Connections = append(s.Connections,
		engine.Connection{Name: "local", Provider: "openai-compatible", BaseURL: down.URL + "/v1"},
		engine.Connection{Name: "nolist", Provider: "openai-compatible", BaseURL: nolist.URL + "/v1"},
		engine.Connection{Name: "wrong", Provider: "openai-compatible", BaseURL: wrong.URL + "/v1"},
		engine.Connection{Name: "typesafe", Provider: "typesafe"})
	if err := a.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	list, err := a.Models(context.Background(), "")
	if !reflect.DeepEqual(list, []string{"fake/fake-model", "fake/summary-large"}) || err == nil ||
		!strings.Contains(err.Error(), "接続 local") || strings.Contains(err.Error(), "nolist") {
		t.Fatalf("一覧: %v %v", list, err)
	}
	out, err := callTool(t, a.tools(roleCoordinator), "list_models", map[string]any{"query": "SUMMARY"})
	if err != nil || !strings.HasPrefix(out, `["fake/summary-large"]`) || !strings.Contains(out, "エラー: 接続 local") {
		t.Fatalf("キーワードで絞り込んだ一覧: %s %v", out, err)
	}
	if _, err := callTool(t, a.tools(roleCoordinator), "list_models", map[string]any{"query": "none"}); err == nil {
		t.Fatal("当てはまるものがなく、つながらない接続先があるのにエラーにしない")
	}
	if err := a.CheckConnections([]string{"nolist"}); err != nil {
		t.Fatalf("一覧の API がないだけの接続先をつながらないとする: %v", err)
	}
	for _, name := range []string{"local", "wrong"} {
		if err := a.CheckConnections([]string{name}); err == nil {
			t.Fatalf("つながらない接続先 %s をエラーにしない", name)
		}
	}
}

// 調査セッションが調べられなかったときは、直し方の案を作らず、調べられなかった理由を利用者に示す。
// コーディネーターには、自分で調べてから伝えるよう頼む。
func TestInvestigationUnavailable(t *testing.T) {
	a, e := openApp(t)
	s, _ := a.Settings()
	s.Investigator = "fake/investigator"
	a.SaveSettings(s)
	e.llm.Answer("investigator", func(fakeai.Request) fakeai.Reply {
		return fakeai.Reply{Status: 401, Text: "API キーが正しくありません"}
	})
	e.llm.Push(fakeai.Reply{Text: "失敗しました。"})
	res, _ := a.SaveTask(AuthorHuman, "", spec(`[{"id": "f", "op": "store.get", "args": {"key": ""}}]`))
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitFor(t, "失敗カードが出ない", func() bool { ok, _ := a.db.HasCard(store.CardFailure, run.ID, time.Time{}); return ok })
	r, _ := a.db.Run(run.ID)
	var rec investigationRecord
	json.Unmarshal(r.Investigation, &rec)
	if rec.Fix != "" || !strings.Contains(rec.Unavailable, "API キーが正しくありません") || rec.Cause != r.Error {
		t.Fatalf("調査の結果: %+v", rec)
	}
	reqs := e.llm.Requests()
	if last := string(reqs[len(reqs)-1]); !strings.Contains(last, "調べられませんでした") || strings.Contains(last, "API キーが正しくありません") {
		t.Fatalf("コーディネーターへの知らせ: %s", last)
	}
}

// 待っていた実行を続けられなくなったら、失敗として終えて調べ、知らせる。
func TestWaitingRunThatCannotContinueFails(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Text: `{"cause": "c", "confidence": "低", "fix": "f"}`})
	e.llm.Push(fakeai.Reply{Text: "失敗しました。"})
	res, _ := a.SaveTask(AuthorHuman, "", spec(`[{"id": "nap", "op": "time.sleep", "args": {"seconds": 3600}}]`))
	run, _ := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, "")
	waitRun(t, a, run.ID, store.RunWaiting)
	a.failToContinue(run.ID, "待機していた実行を再開できません: x")
	waitFor(t, "失敗カードが出ない", func() bool { ok, _ := a.db.HasCard(store.CardFailure, run.ID, time.Time{}); return ok })
	if r, _ := a.db.Run(run.ID); r.Status != store.RunFailed || r.Error != "待機していた実行を再開できません: x" {
		t.Fatalf("実行: %s %s", r.Status, r.Error)
	}
}

// andy.db に書けない・読めないときは、チャットに出せないので、andy.db を通さずに知らせる。
// 同じ知らせは、利用者が閉じるまで重ねない。
func TestAlertWhenAndyDBFails(t *testing.T) {
	a, _ := openApp(t)
	var mu sync.Mutex
	var published []string
	a.Subscribe(func(topic string, data any) {
		if text, ok := data.(string); ok && topic == TopicAlerts {
			mu.Lock()
			published = append(published, text)
			mu.Unlock()
		}
	})
	_ = a.db.Close()

	tr := newTroubles()
	tick := func() {
		a.tick(time.Now(), time.Now(), nil, tr)
		tr.sweep()
	}
	tick()
	tick()
	a.notify("タスク「日報」を起動できませんでした: ブラウザがありません")
	alerts := a.Alerts()
	count := func(alerts []string, prefix string) int {
		n := 0
		for _, s := range alerts {
			if strings.HasPrefix(s, prefix) {
				n++
			}
		}
		return n
	}
	if count(alerts, "スケジュールと監視フォルダのタスクを読めません: ") != 1 ||
		count(alerts, "タスク「日報」を起動できませんでした: ブラウザがありません(チャットに出せません): ") != 1 {
		t.Fatalf("知らせ: %q", alerts)
	}
	// 知らせは足してから伝えるので、裏で増えた知らせ(コーディネーターが答えられないなど)が伝わるのを待って比べる。
	waitFor(t, "画面に伝えた知らせが Alerts と合わない", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal(published, a.Alerts())
	})

	a.DismissAlerts(a.Alerts())
	if got := a.Alerts(); len(got) != 0 {
		t.Fatalf("閉じたあとの知らせ: %q", got)
	}
	tick()
	if got := a.Alerts(); len(got) != 0 {
		t.Errorf("続いているトラブルを、閉じたあとに毎秒知らせ直しています: %q", got)
	}
	tr.fresh(troubleKey{at: "triggers"}, nil) // 一度直った
	tick()
	if got := a.Alerts(); count(got, "スケジュールと監視フォルダのタスクを読めません: ") != 1 {
		t.Errorf("直ったあとに同じトラブルが起きたら、また知らせる: %q", got)
	}
}

// 承認したことを、対象のタスクが消えていてできなかったときは、押し直してもできないので承認カードを取り下げる。
// (そのほかの理由でできなかったときは承認待ちに戻す。store の TestReopenApproval)
func TestApprovalIsWithdrawnWhenItsTaskIsGone(t *testing.T) {
	a, _ := openApp(t)
	res, err := a.SaveTask(AuthorHuman, "", spec(storeSteps))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := a.SetEnabled(AuthorAI, res.Task.ID, false)
	if err != nil || ap == "" {
		t.Fatal("AI の無効化が承認を待たない", err)
	}
	if err := a.db.DeleteTask(res.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(ap, DecisionApprove, nil); err == nil {
		t.Fatal("消えたタスクの無効化を承認できた")
	}
	if v, err := a.ApprovalView(ap); err != nil || v.Status != store.ApprovalSuperseded {
		t.Fatalf("消えたタスクの承認を取り下げない: %+v %v", v, err)
	}

	// 人がタスクを消したら、AI の変更の承認待ちも取り下げる。
	res, err = a.SaveTask(AuthorHuman, "", spec(storeSteps))
	if err != nil {
		t.Fatal(err)
	}
	change, err := a.SaveTask(AuthorAI, res.Task.ID, spec(artifactSteps))
	if err != nil || change.Approval == "" {
		t.Fatal("AI の変更が承認を待たない", err)
	}
	if _, err := a.DeleteTask(AuthorHuman, res.Task.ID); err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(change.Approval, DecisionApprove, nil); err == nil {
		t.Fatal("消えたタスクの変更を承認できた")
	}
	if v, err := a.ApprovalView(change.Approval); err != nil || v.Status != store.ApprovalSuperseded {
		t.Fatalf("消えたタスクの変更の承認を取り下げない: %+v %v", v, err)
	}
}

// 秘密情報の入力の依頼は、前から値があっても入れ直せて、入れられるのは 1 度だけ。
func TestSecretRequestIsSubmittedOnce(t *testing.T) {
	a, e := openApp(t)
	const origin, name = "https://example.com", "password"
	if err := a.SetSecret(origin, name, "old"); err != nil {
		t.Fatal(err)
	}
	if err := a.RequestSecret(origin, name, "ログインに失敗したので入れ直してください"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := a.db.Chat(0, 10)
	id := msgs[len(msgs)-1].CardRef
	if r, err := a.SecretRequest(id); err != nil || r.Done {
		t.Fatalf("値があると入力済みになる: %+v %v", r, err)
	}
	if err := a.SubmitSecret(id, "new"); err != nil {
		t.Fatal(err)
	}
	if err := a.SubmitSecret(id, "again"); err == nil {
		t.Fatal("同じ依頼に 2 度入れられる")
	}
	if v, _ := e.keys.Get(secret.Account(origin, name)); v != "new" {
		t.Fatalf("値 %q", v)
	}
	if r, _ := a.SecretRequest(id); !r.Done {
		t.Fatal("入れたのに入力済みにならない")
	}
}

// キーチェーンから消せなかった秘密情報は、一覧に残して消し直せる。
type undeletableKeys struct {
	*secret.Memory
	fail bool
}

func (k *undeletableKeys) Delete(account string) error {
	if k.fail {
		return errors.New("キーチェーンがロックされています")
	}
	return k.Memory.Delete(account)
}

func TestDeleteSecretCanBeRetried(t *testing.T) {
	keys := &undeletableKeys{Memory: &secret.Memory{}, fail: true}
	a, err := Open(Options{DataDir: t.TempDir(), Secrets: keys})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if err := a.SetSecret("https://example.com", "password", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteSecret("https://example.com", "password"); err == nil {
		t.Fatal("キーチェーンから消せなくても成功する")
	}
	if ok, _ := a.HasSecret("https://example.com", "password"); !ok {
		t.Fatal("キーチェーンに残った秘密情報が一覧から消えた")
	}
	keys.fail = false
	if err := a.DeleteSecret("https://example.com", "password"); err != nil {
		t.Fatal(err)
	}
	if _, err := keys.Get(secret.Account("https://example.com", "password")); err == nil {
		t.Fatal("キーチェーンに残っている")
	}
}

// 同じ名前のファイルを 2 つ添えても、どちらも残す(貼り付けた画像はどれも image.png になる)。
func TestChatKeepsAttachmentsWithTheSameName(t *testing.T) {
	a, _ := openApp(t)
	if err := a.Chat("見てください", []Attachment{{Name: "image.png", Data: []byte("1")}, {Name: "image.png", Data: []byte("2")},
		{Name: "image (2).png", Data: []byte("3")}}); err != nil {
		t.Fatal(err)
	}
	msgs, _ := a.db.Chat(0, 10)
	got := msgs[0].Attachments
	if len(got) != 3 || got[0] == got[1] || got[1] == got[2] || !strings.HasSuffix(got[1], "/image (2).png") {
		t.Fatalf("添付 %v", got)
	}
	for i, name := range got {
		if b, err := a.db.ArtifactRead(name); err != nil || string(b) != fmt.Sprint(i+1) {
			t.Fatalf("%s: %q %v", name, b, err)
		}
	}
}

// LLM が答えられなかった回も会話に残し、次の回で利用者の発言を続けて送らない。
func TestCoordinatorKeepsTurnsAlternatingAfterAnError(t *testing.T) {
	a, e := openApp(t)
	e.llm.Push(fakeai.Reply{Status: http.StatusBadRequest, Text: "壊れた要求です"})
	if err := a.Chat("1 回目", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "答えられなかった回を記録しない", func() bool { h, _ := a.db.History(); return len(h) == 2 })
	e.llm.Push(fakeai.Reply{Text: "はい"})
	if err := a.Chat("2 回目", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "2 回目に答えない", func() bool { h, _ := a.db.History(); return len(h) == 4 })
	h, _ := a.db.History()
	var roles []string
	for _, r := range h {
		var m llm.Message
		if err := json.Unmarshal(r, &m); err != nil {
			t.Fatal(err)
		}
		roles = append(roles, m.Role)
	}
	if !slices.Equal(roles, []string{"user", "assistant", "user", "assistant"}) {
		t.Fatalf("発言の順 %v", roles)
	}
}

// 1 回のやりとりが上限より長くなっても、その回の会話を残す。
func TestSaveHistoryKeepsTheLastTurn(t *testing.T) {
	a, _ := openApp(t)
	history := []llm.Message{{Role: "user", Text: "前の回"}, {Role: "assistant", Text: "はい"}, {Role: "user", Text: "この回"}}
	for range maxHistory {
		history = append(history, llm.Message{Role: "assistant", Text: "考え中"})
	}
	if err := a.saveHistory(history); err != nil {
		t.Fatal(err)
	}
	h, _ := a.db.History()
	var first llm.Message
	if len(h) > 0 {
		json.Unmarshal(h[0], &first)
	}
	if len(h) != maxHistory+1 || first.Text != "この回" {
		t.Fatalf("%d 件、最初 %q", len(h), first.Text)
	}
}

// 画面は、直していない承認では null を送る。直していないものとして扱う。
func TestDecideWithNullEdit(t *testing.T) {
	a, _ := openApp(t)
	res, err := a.SaveTask(AuthorAI, "", spec(storeSteps))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Decide(res.Approval, DecisionApprove, json.RawMessage("null")); err != nil {
		t.Fatal(err)
	}
}

func TestOldPauseCarriesOver(t *testing.T) {
	e := newEnv(t)
	db, err := store.Open(e.dir)
	if err != nil {
		t.Fatal(err)
	}
	// 設定の中に一時停止を置いていたころの andy.db。
	if err := db.SetSetting(settingsKey, map[string]any{"connections": []any{}, "paused": true}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	a := e.open() // 開くときに設定を保存するので、古い値はここで消える
	if p, err := a.Paused(); err != nil || !p {
		t.Fatalf("一時停止が引き継がれない: %v %v", p, err)
	}
	a.Close()
	a = e.open()
	defer a.Close()
	if p, _ := a.Paused(); !p {
		t.Fatal("開き直すと一時停止が外れる")
	}
}

func TestTroublesAlertWhenTheErrorChanges(t *testing.T) {
	tr := newTroubles()
	key := troubleKey{"t", "x"}
	if !tr.fresh(key, errors.New("locked")) || tr.fresh(key, errors.New("locked")) {
		t.Fatal("同じトラブルは起きたときに一度だけ知らせる")
	}
	tr.sweep()
	if tr.fresh(key, errors.New("locked")) {
		t.Fatal("続いているトラブルを知らせ直しています")
	}
	if !tr.fresh(key, errors.New("disk I/O error")) {
		t.Fatal("トラブルが変わったら知らせる")
	}
	tr.sweep()
	tr.keep(scope{task: "t"}) // 確かめられなかった回は覚えておく
	tr.sweep()
	if tr.fresh(key, errors.New("disk I/O error")) {
		t.Fatal("確かめられなかった回のあとに知らせ直しています")
	}
	tr.sweep()
	tr.sweep() // 確かめなくなったトラブルは忘れる
	if !tr.fresh(key, errors.New("disk I/O error")) {
		t.Fatal("確かめなくなったトラブルを覚えています")
	}
	if !tr.fresh(troubleKey{"t", "y"}, errors.New("")) {
		t.Fatal("文のないエラーも知らせる")
	}
}

func TestFolderSourceAtTheRoot(t *testing.T) {
	sep := string(filepath.Separator)
	root := filepath.VolumeName(t.TempDir()) + sep
	got := Trigger{Type: TriggerFolder, Folder: root, Pattern: "*.pdf"}.source()
	if want := scenario.SrcFolder(root + "*.pdf"); got != want {
		t.Fatalf("%q, want %q", got, want)
	}
	if got := (Trigger{Type: TriggerFolder, Folder: root + "in", Pattern: ".."}).source(); got != scenario.SrcFolder(root+"in"+sep+"..") {
		t.Fatalf("%q", got)
	}
}

// 監視フォルダの 1 つが読めなくても、同じタスクのほかの監視フォルダのファイルは渡す。
func TestFolderTriggerWithAnUnreadableFolder(t *testing.T) {
	a, _ := openApp(t)
	gone, folder := filepath.Join(t.TempDir(), "gone"), t.TempDir()
	sp := spec(`[{"id": "r", "op": "file.read", "with": {"path": "$trigger.file // \"\""}, "as": "x"},
		{"id": "s", "op": "store.set", "args": {"key": "got"}, "with": {"value": "$x"}}]`)
	sp.Triggers = []Trigger{{Type: TriggerFolder, Folder: gone}, {Type: TriggerFolder, Folder: folder}}
	if _, err := a.SaveTask(AuthorHuman, "", sp); err != nil {
		t.Fatal(err)
	}
	fs, tr := newFolderScan(), newTroubles()
	scan := func() {
		fs.round()
		a.tick(time.Now(), time.Now(), fs, tr)
		tr.sweep()
		fs.troubles.sweep()
	}
	scan()
	p := filepath.Join(folder, "a.txt")
	os.WriteFile(p, []byte("hello"), 0o600)
	old := time.Now().Add(-time.Minute)
	os.Chtimes(p, old, old)
	scan() // 大きさを覚える
	scan()
	waitFor(t, "読めない監視フォルダがあると、ほかの監視フォルダのファイルを渡さない", func() bool { v, _, _ := a.db.StoreGet("got"); return v == "hello" })
	n := 0
	msgs, _ := a.db.Chat(0, 100)
	for _, m := range msgs {
		if strings.Contains(m.Text, "監視フォルダ "+gone+" を読めない") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("読めない監視フォルダの知らせが %d 回", n)
	}
}

// 保存できなかった状態は、実行の記録を書き直すときに書かない(送っていないステップを送信の途中にしない)。
func TestJournalKeepsStateWhenSaveFails(t *testing.T) {
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	run := &store.Run{ID: "r", State: json.RawMessage(`{"old":true}`)}
	j := &journal{a: &App{db: db}, run: run}
	if err := j.Save(&engine.State{Pending: "send"}); err == nil {
		t.Fatal("閉じた andy.db に保存できました")
	}
	if string(run.State) != `{"old":true}` {
		t.Fatalf("保存できなかった状態: %s", run.State)
	}
}

// 単発実行の承認カードのシナリオを読めなくても、拒否はできる(承認はできない)。
func TestRejectUnreadableOneShot(t *testing.T) {
	a, _ := openApp(t)
	if err := a.db.CreateApproval(&store.Approval{ID: "x", Kind: store.ApprovalOneShot, Payload: json.RawMessage(`[]`)}); err != nil {
		t.Fatal(err)
	}
	if err := a.Decide("x", DecisionOnce, nil); err == nil || !strings.Contains(err.Error(), "読めない") {
		t.Fatal(err)
	}
	if err := a.Decide("x", DecisionReject, nil); err != nil {
		t.Fatal(err)
	}
}

// コーディネーターの LLM を選んでいなければ、実行の失敗を答えさせずに失敗カードだけを出し、選んだあとの最初の回に伝える。
func TestFailureWithoutCoordinator(t *testing.T) {
	a, e := openApp(t)
	s, _ := a.Settings()
	s.Coordinator = ""
	if err := a.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"r1", "r2"} {
		r := &store.Run{ID: id, Trigger: json.RawMessage(`{}`), Status: store.RunFailed, ErrorStep: "send"}
		if err := a.db.CreateRun(r); err != nil {
			t.Fatal(err)
		}
		a.reportFailure(r, investigationRecord{Investigation: Investigation{Cause: "要素がありません"}})
	}
	waitFor(t, "失敗カードを出さない", func() bool { msgs, _ := a.db.Chat(0, 10); return len(msgs) == 2 })
	msgs, _ := a.db.Chat(0, 10)
	for _, m := range msgs {
		if m.CardKind != store.CardFailure {
			t.Fatalf("失敗カードのほかに出しました: %+v", m)
		}
	}
	// 修正の依頼のようなお知らせは、答えられないことを知らせたうえで、次に答えるときに添える。
	a.coord.wake("実行 r1 を直してください")
	waitFor(t, "答えられないことを知らせない", func() bool { msgs, _ := a.db.Chat(0, 10); return len(msgs) == 3 })
	s.Coordinator = "fake/fake-model"
	if err := a.SaveSettings(s); err != nil {
		t.Fatal(err)
	}
	e.llm.Push(fakeai.Reply{Text: "はい"})
	if err := a.Chat("こんにちは", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "答えない", func() bool { return len(e.llm.Requests()) > 0 })
	if req := string(e.llm.Requests()[0]); !strings.Contains(req, "実行 r1 がステップ send で失敗し") || !strings.Contains(req, "実行 r2 がステップ send で失敗し") {
		t.Fatalf("失敗を伝えていません: %s", req)
	}
	if req := string(e.llm.Requests()[0]); !strings.Contains(req, "実行 r1 を直してください") {
		t.Fatalf("修正の依頼を伝えていません: %s", req)
	}
}

// 添付を保存できなければ、添付のない発言も残さない。
func TestChatWithUnsavableAttachment(t *testing.T) {
	a, e := openApp(t)
	// アーティファクトのフォルダを作れないようにする。
	if err := os.WriteFile(filepath.Join(e.dir, "artifact-files"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Chat("見てください", []Attachment{{Name: "a.txt", Data: []byte("1")}}); err == nil {
		t.Fatal("保存できない添付を受け付けました")
	}
	if msgs, _ := a.db.Chat(0, 10); len(msgs) != 0 {
		t.Fatalf("%+v", msgs[0])
	}
}

// 決めている途中に読んだ承認は、読み終える前に決め終えていても、決めている途中かもしれないものとして見せる
// (決めたことをできずに承認待ちに戻ったとき、画面が直しかけのものを捨てないように)。
func TestApprovalReadDuringDecisionIsDeciding(t *testing.T) {
	var d decisions
	read := func(f func()) bool {
		got, _ := d.during("a1", func() error { f(); return nil })
		return got
	}
	if read(func() {}) {
		t.Error("決めていないのに、決めている途中と見せました")
	}
	if !read(func() { d.begin("a1"); d.end("a1", false) }) {
		t.Error("読む間に決め始めて決め終えたのに、決めている途中と見せませんでした")
	}
	d.begin("a1")
	d.begin("a1")
	d.end("a1", true)
	if !read(func() {}) {
		t.Error("もう一方がまだ決めている途中なのに、決め終えたと見せました")
	}
	d.end("a1", false)
	if read(func() {}) {
		t.Error("決め終えたのに、決めている途中と見せました")
	}
	// 決まった承認の回数は忘れる。忘れる間に読んでも、決めている途中かもしれないものとして見せる。
	d.begin("a1")
	if !read(func() { d.end("a1", true) }) {
		t.Error("読む間に決め終えたのに、決めている途中と見せませんでした")
	}
	if len(d.gen) != 0 || len(d.count) != 0 {
		t.Errorf("決まった承認を覚えています: %v %v", d.gen, d.count)
	}
	if read(func() { d.begin("a2"); d.end("a2", true) }) {
		t.Error("ほかの承認を決めただけなのに、決めている途中と見せました")
	}
}

// 一時停止の値が壊れていても開き、勝手に動かさないよう一時停止にして知らせる。
func TestOpenWithBrokenPause(t *testing.T) {
	e := newEnv(t)
	a := e.open()
	if err := a.db.SetSetting(pausedKey, "壊れた値"); err != nil {
		t.Fatal(err)
	}
	a.Close()
	a = e.open()
	defer a.Close()
	if p, err := a.Paused(); err != nil || !p {
		t.Fatal(p, err)
	}
	if !slices.ContainsFunc(a.Alerts(), func(s string) bool { return strings.Contains(s, "一時停止しています") }) {
		t.Fatal(a.Alerts())
	}
}

// タスクを消すときは、動いている実行のエンジンが止まるまで待ってから消す(消したタスクの実行が、あとで送らないように)。
func TestDeleteTaskWaitsForRunningRuns(t *testing.T) {
	a, _ := openApp(t)
	started := make(chan struct{})
	var after atomic.Bool
	a.ops.Add(&engine.Op{OpSpec: &scenario.OpSpec{Name: "test.block"}, Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // 止まるまでに時間のかかる操作
		after.Store(true)
		return nil, ctx.Err()
	}})
	res, err := a.SaveTask(AuthorHuman, "", spec(`[{"id": "b", "op": "test.block"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.StartTask(res.Task.ID, RunTrigger{Type: TriggerManual}, ""); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := a.DeleteTask(AuthorHuman, res.Task.ID); err != nil {
		t.Fatal(err)
	}
	if !after.Load() {
		t.Fatal("実行が止まる前にタスクを消しました")
	}
}

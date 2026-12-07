package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func open(t *testing.T) *DB { t.Helper(); return openAt(t, t.TempDir()) }

func openAt(t *testing.T, dir string) *DB {
	t.Helper()
	d, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestVersions(t *testing.T) {
	d := open(t)
	task := &Task{ID: "t1", Title: "x", Enabled: true}
	if err := d.CreateTask(task, &Version{Scenario: json.RawMessage(`{}`), Triggers: json.RawMessage(`[]`), Report: json.RawMessage(`{}`), Author: "ai", Status: VersionPending}); err != nil {
		t.Fatal(err)
	}
	got, _ := d.Task("t1")
	if got.ActiveVersion != 0 {
		t.Fatalf("承認前に有効なバージョンがある: %d", got.ActiveVersion)
	}
	v2 := &Version{TaskID: "t1", Scenario: json.RawMessage(`{}`), Triggers: json.RawMessage(`[]`), Report: json.RawMessage(`{}`), Author: "ai", Status: VersionPending}
	if err := d.AddVersion(v2); err != nil {
		t.Fatal(err)
	}
	if v1, _ := d.Version("t1", 1); v1.Status != VersionRejected {
		t.Fatalf("前の承認待ちが残っている: %s", v1.Status)
	}
	if err := d.Activate("t1", 1); err != ErrNotFound {
		t.Fatalf("取り下げたバージョンを有効にできる: %v", err)
	}
	if err := d.Activate("t1", 2); err != nil {
		t.Fatal(err)
	}
	got, _ = d.Task("t1")
	if p, _ := d.PendingVersion("t1"); got.ActiveVersion != 2 || p != nil {
		t.Fatalf("有効にできていない: %d %v", got.ActiveVersion, p)
	}
	if err := d.DeleteTask("t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Version("t1", 2); err != ErrNotFound {
		t.Fatalf("タスクを消してもバージョンが残っている: %v", err)
	}
}

func TestRunsAndEvents(t *testing.T) {
	d := open(t)
	r := &Run{ID: "r1", TaskID: "t", Scenario: json.RawMessage(`{}`), Trigger: json.RawMessage(`{}`), Status: RunRunning}
	if err := d.CreateRun(r); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := d.AddEvent("r1", "t", Event{Step: "s", Kind: "op", Message: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := d.CountOps("t", "r1", "s", time.Now().Add(-time.Minute)); n != 3 {
		t.Fatalf("回数 %d", n)
	}
	r.Status, r.ErrorStep, r.Error = RunFailed, "s", "boom"
	if err := d.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	got, _ := d.Run("r1")
	if got.EndedAt != nil {
		t.Fatal("決定前の失敗は終わっていない扱いにする")
	}
	r.Decision = "skip"
	r.Status = RunCanceled
	d.UpdateRun(r)
	if n, _ := d.DeleteRunsBefore(time.Now().Add(time.Second)); n != 1 {
		t.Fatalf("消した数 %d", n)
	}
	if ev, _ := d.Events("r1", 0); len(ev) != 0 {
		t.Fatal("実行と一緒に記録も消す")
	}
}

func TestArtifactsStayInDataFolder(t *testing.T) {
	d := open(t)
	for _, bad := range []string{"../x", "/etc/passwd", "a/../../x", "", ".", "./", "a/..", "a/"} {
		if err := d.ArtifactSave(bad, []byte("x")); err == nil {
			t.Errorf("%q を保存できてしまう", bad)
		}
	}
	if err := d.ArtifactSave("a/b.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if b, err := d.ArtifactRead("a/b.txt"); err != nil || string(b) != "hi" {
		t.Fatal(b, err)
	}
	// 置き換えると、前の中身のファイルは残らない。
	if err := d.ArtifactSave("a/b.txt", []byte("hey")); err != nil {
		t.Fatal(err)
	}
	if b, _ := d.ArtifactRead("a/b.txt"); string(b) != "hey" {
		t.Fatal(string(b))
	}
	if files, _ := filepath.Glob(filepath.Join(d.dir, contentDir, "*")); len(files) != 1 {
		t.Fatal(files)
	}
	if l, _ := d.ArtifactList("a/"); len(l) != 1 || l[0].Size != 3 {
		t.Fatal(l)
	}
	if n, _ := d.DeleteArtifactsBefore(time.Now().Add(time.Second)); n != 1 {
		t.Fatal(n)
	}
	if _, err := d.ArtifactRead("a/b.txt"); err == nil {
		t.Fatal("消えていない")
	}
}

func TestKVAndChat(t *testing.T) {
	d := open(t)
	d.StoreSet("p:a", map[string]any{"n": 1})
	d.StoreSet("q", 1)
	if k, _ := d.StoreList("p:"); len(k) != 1 {
		t.Fatal(k)
	}
	v, ok, _ := d.StoreGet("p:a")
	if !ok || v.(map[string]any)["n"].(float64) != 1 {
		t.Fatal(v)
	}
	for _, s := range []string{"1", "2", "3"} {
		d.AddChat(&ChatMessage{Role: "user", Text: s})
	}
	last, _ := d.Chat(0, 2)
	if len(last) != 2 || last[0].Text != "2" || last[1].Text != "3" {
		t.Fatal(last)
	}
	prev, _ := d.Chat(last[0].ID, 10)
	if len(prev) != 1 || prev[0].Text != "1" {
		t.Fatal(prev)
	}
}

// 承認したことをできなかった承認は承認待ちに戻す。その間にタスクの同じ種類の承認待ちができていれば、戻さずに取り下げる。
func TestReopenApproval(t *testing.T) {
	d := open(t)
	for _, id := range []string{"a1", "a2"} {
		if err := d.CreateApproval(&Approval{ID: id, Kind: ApprovalTask, TaskID: "t", Payload: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DecideApproval(id, ApprovalApproved); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.ReopenApproval("a1"); err != nil {
		t.Fatal(err)
	}
	if err := d.ReopenApproval("a2"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"a1": ApprovalPending, "a2": ApprovalSuperseded} {
		if ap, _ := d.Approval(id); ap.Status != want {
			t.Fatalf("%s: %s(期待は %s)", id, ap.Status, want)
		}
	}
	// 承認待ちのものは、戻すことも取り下げることもしない。
	if err := d.ReopenApproval("a1"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if ap, _ := d.Approval("a1"); ap.Status != ApprovalPending {
		t.Fatalf("承認待ちのものを取り下げました: %s", ap.Status)
	}
}

// 添付ファイルの一覧を読めない発言があっても、ほかの発言は読める。
func TestChatWithUnreadableAttachments(t *testing.T) {
	d := open(t)
	for _, s := range []string{"1", "2"} {
		d.AddChat(&ChatMessage{Role: "user", Text: s, Attachments: []string{"chat/x/a.txt"}})
	}
	if _, err := d.db.Exec(`UPDATE chat SET attachments = '[' WHERE text = '1'`); err != nil {
		t.Fatal(err)
	}
	got, err := d.Chat(0, 10)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if got[0].Problem == "" || got[1].Problem != "" || len(got[1].Attachments) != 1 {
		t.Fatalf("%+v %+v", got[0], got[1])
	}
}

// 失敗した実行が動き始めたら前の失敗の調べた結果を消し、失敗カードは調べ終えたあとに出したものだけを数える。
func TestRefailedRunIsInvestigatedAgain(t *testing.T) {
	d := open(t)
	r := &Run{ID: "r1", TaskID: "t", Scenario: json.RawMessage(`{}`), Trigger: json.RawMessage(`{}`), Status: RunFailed}
	if err := d.CreateRun(r); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.SetInvestigation(r, map[string]string{"cause": "c"}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := d.AddChat(&ChatMessage{Role: "coordinator", Text: "失敗", CardKind: CardFailure, CardRef: "r1"}); err != nil {
		t.Fatal(err)
	}
	r.Status = RunRunning
	if err := d.UpdateRun(r); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Run("r1"); got.Investigation != nil {
		t.Fatalf("前の失敗の調べた結果が残っています: %s", got.Investigation)
	}
	// 違うエラーでまた失敗したら(再開できなかったときなど)、前の失敗の調べた結果を消す。同じ失敗の保存では消さない。
	r.Status, r.Error = RunFailed, "前のエラー"
	d.UpdateRun(r)
	d.SetInvestigation(r, map[string]string{"cause": "前"})
	d.UpdateRun(r)
	if got, _ := d.Run("r1"); got.Investigation == nil {
		t.Fatal("同じ失敗の保存で調べた結果を消しました")
	}
	r.Error = "続けられません"
	d.UpdateRun(r)
	if got, _ := d.Run("r1"); got.Investigation != nil {
		t.Fatalf("違うエラーの失敗に前の調べた結果が残っています: %s", got.Investigation)
	}
	r.Status = RunRunning
	d.UpdateRun(r)
	// 再開する前の失敗を調べ終えても、動いている実行には残さない。
	if ok, err := d.SetInvestigation(&Run{ID: "r1"}, map[string]string{"cause": "古い"}); err != nil || ok {
		t.Fatal("再開した実行に前の失敗の調べた結果を残しました", err)
	}
	if ok, _ := d.HasCard(CardFailure, "r1", time.Now().Add(time.Second)); ok {
		t.Fatal("調べ終える前のカードを数えました")
	}
	if ok, _ := d.HasCard(CardFailure, "r1", time.Time{}); !ok {
		t.Fatal("カードを数えません")
	}
}

// 前のバージョンが artifacts/<名前> に置いた中身は、移す前も読め、MoveOldArtifacts で新しい置き方へ移る。
// 中身がもうない行は消える。
func TestArtifactsInNamedFilesAreMoved(t *testing.T) {
	dir := t.TempDir()
	d := openAt(t, dir)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) { t.Helper(); _, err := d.db.Exec(q, args...); must(err) }
	exec(`DROP TABLE artifacts`)
	exec(`CREATE TABLE artifacts (name TEXT PRIMARY KEY, size INTEGER NOT NULL, task_id TEXT NOT NULL, saved_at INTEGER NOT NULL)`)
	for _, name := range []string{"old/a.txt", "old/sub/b.txt", "gone.txt"} {
		exec(`INSERT INTO artifacts VALUES (?, 3, 't', ?)`, name, now())
	}
	for _, name := range []string{"old/a.txt", "old/sub/b.txt"} {
		must(os.MkdirAll(filepath.Join(dir, "artifacts", filepath.Dir(name)), 0o700))
		must(os.WriteFile(filepath.Join(dir, "artifacts", name), []byte("old"), 0o600))
	}
	must(d.Close())

	d = openAt(t, dir)
	if b, err := d.ArtifactRead("old/a.txt"); err != nil || string(b) != "old" {
		t.Fatal(string(b), err)
	}
	must(d.MoveOldArtifacts())
	for _, name := range []string{"old/a.txt", "old/sub/b.txt"} {
		if b, err := d.ArtifactRead(name); err != nil || string(b) != "old" {
			t.Fatal(name, string(b), err)
		}
	}
	if l, err := d.ArtifactList(""); err != nil || len(l) != 2 {
		t.Fatal(l, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "artifacts")); !os.IsNotExist(err) {
		t.Fatal("前の置き場所が残っています", err)
	}
	must(d.MoveOldArtifacts()) // 移し終えたあとに呼んでも何も変わらない
	must(d.ArtifactSave("old/a.txt", []byte("new")))
	if b, _ := d.ArtifactRead("old/a.txt"); string(b) != "new" {
		t.Fatal(string(b))
	}
	if n, err := d.DeleteArtifactsBefore(time.Now().Add(time.Second)); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, contentDir, "*")); len(files) != 0 {
		t.Fatal(files)
	}
}

// 日本語の前方一致でも一覧できる。
func TestPrefixInJapanese(t *testing.T) {
	d := open(t)
	for _, err := range []error{d.ArtifactSave("レポート/a.txt", []byte("x")), d.ArtifactSave("レポ/b.txt", []byte("x")), d.StoreSet("日報:1", 1)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if l, err := d.ArtifactList("レポート/"); err != nil || len(l) != 1 {
		t.Fatal(l, err)
	}
	if keys, err := d.StoreList("日報:"); err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
}

// 前のバージョンの入力の依頼は、秘密情報があれば入力済みとして引き継ぐ。
func TestOldSecretRequestsCarryOver(t *testing.T) {
	dir := t.TempDir()
	d := openAt(t, dir)
	for _, q := range []string{`DROP TABLE secret_requests`,
		`CREATE TABLE secret_requests (id TEXT PRIMARY KEY, origin TEXT NOT NULL, name TEXT NOT NULL, reason TEXT NOT NULL, created_at INTEGER NOT NULL)`,
		`INSERT INTO secret_requests VALUES ('s1', 'https://a.example', 'pw', '', 1), ('s2', 'https://b.example', 'pw', '', 1)`,
		`INSERT INTO secrets VALUES ('https://a.example', 'pw')`} {
		if _, err := d.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d = openAt(t, dir)
	for id, want := range map[string]bool{"s1": true, "s2": false} {
		if r, err := d.SecretRequest(id); err != nil || r.Done != want {
			t.Fatalf("%s: %+v %v", id, r, err)
		}
	}
	if ok, err := d.SetSecretRequestDone("s2", true); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := d.SetSecretRequestDone("s2", true); err != nil || ok {
		t.Fatal("2 度済んだことにできる", ok, err)
	}
}

func TestDeleteArtifacts(t *testing.T) {
	d := open(t)
	for _, n := range []string{"chat/a/1.txt", "chat/a/2.txt", "keep.txt"} {
		if err := d.ArtifactSave(n, []byte(n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.DeleteArtifacts([]string{"chat/a/1.txt", "chat/a/2.txt"}); err != nil {
		t.Fatal(err)
	}
	list, err := d.ArtifactList("")
	if err != nil || len(list) != 1 || list[0].Name != "keep.txt" {
		t.Fatalf("%+v %v", list, err)
	}
	entries, _ := os.ReadDir(filepath.Join(d.dir, contentDir))
	if len(entries) != 1 {
		t.Fatalf("消したアーティファクトの中身が残っています: %d", len(entries))
	}
}

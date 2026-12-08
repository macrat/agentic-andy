package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/ops/ai"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/macrat/agentic-andy/internal/text"
)

// coordinator は画面のチャットの相手。会話は 1 本だけで、順番に 1 つずつ答える。
type coordinator struct {
	a *App

	mu      sync.Mutex
	notes   []string // 次の発言に添えるお知らせ
	queue   []turn
	working bool
	// thinkingMu は、考えているかを読んで知らせるのを一つずつにする(知らせが入れ替わって、最後に古い状態が届かないように)。
	thinkingMu sync.Mutex
}

// publishThinking は、いま考えているかを知らせる。
func (c *coordinator) publishThinking() {
	c.thinkingMu.Lock()
	defer c.thinkingMu.Unlock()
	c.mu.Lock()
	w := c.working
	c.mu.Unlock()
	c.a.bus.Publish(TopicThinking, w)
}

type turn struct {
	text   string
	images []llm.Image
	// after は、コーディネーターが答え終えたあと(答えられなくても。アプリを閉じて止めたときは呼ばない)に呼ぶ。
	after func()
	// note は、利用者が求めていない知らせのとき、コーディネーターの LLM を選んでいなければ、答えさせずに
	// 次に答えるときに添えるもの(選んでいないのは想定どおりの状態なので、エラーを出さない)。
	note string
	// notice は、利用者の発言でないお知らせ(wake)の本文。コーディネーターの LLM を選んでいなければ、知らせたうえで
	// 次に答えるときに添える(選んだあとで、修正の依頼などに答えられるように)。
	notice string
}

func newCoordinator(a *App) *coordinator { return &coordinator{a: a} }

// Attachment はチャットに添えたファイル。
type Attachment struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Chat は利用者の発言をコーディネーターに渡す。添えたファイルはアーティファクトとして保存する。
func (a *App) Chat(msg string, files []Attachment) error {
	if strings.TrimSpace(msg) == "" && len(files) == 0 {
		return errors.New("発言が空です")
	}
	// 添付を保存してから発言を残す(保存できなければ、添付のない発言も残さない)。
	t := turn{text: msg}
	var names []string
	used := map[string]bool{} // 貼り付けた画像はどれも同じ名前のことがあるので、番号を付けて分ける
	dir := "chat/" + time.Now().Format("20060102-150405") + "-" + rand.Text()[:6]
	for _, f := range files {
		base := filepath.Base(f.Name)
		if base == "." || base == ".." || base == string(filepath.Separator) {
			base = "添付" // 名前のないファイル(フォルダの名前にしない)
		}
		file := base
		for n := 2; used[file]; n++ {
			file = text.Numbered(base, n)
		}
		used[file] = true
		name := dir + "/" + file
		if err := a.db.ArtifactSave(name, f.Data); err != nil {
			return a.dropAttachments(names, err)
		}
		names = append(names, name)
		if mt := mime.TypeByExtension(strings.ToLower(path.Ext(f.Name))); mt == "image/png" || mt == "image/jpeg" {
			t.images = append(t.images, llm.Image{MIME: mt, Data: f.Data})
		}
	}
	if err := a.db.AddChat(&store.ChatMessage{Role: "user", Text: msg, Attachments: names}); err != nil {
		return a.dropAttachments(names, err)
	}
	if len(names) > 0 {
		t.text += "\n\n[添付ファイル(アーティファクトとして保存済み。artifact.read で読める)]\n- " + strings.Join(names, "\n- ")
	}
	a.bus.Publish(TopicChat, nil)
	a.coord.enqueue(t)
	return nil
}

// dropAttachments は、発言を残せなかったときに、保存した添付を消して err を返す。
func (a *App) dropAttachments(names []string, err error) error {
	if len(names) == 0 {
		return err
	}
	if derr := a.db.DeleteArtifacts(names); derr != nil {
		err = errors.Join(err, fmt.Errorf("保存した添付を消せません: %w", derr))
	}
	return err
}

// maxNotes は、次の発言に添えるお知らせの数の上限。超えたら古いものから捨てる(LLM を長く選ばないままでも、
// 溜まり続けないように)。
const maxNotes = 50

// note は、次にコーディネーターが動くときに伝えるお知らせを足す。
func (c *coordinator) note(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.notes = append(c.notes, text)
	c.trimNotes()
}

// trimNotes は、お知らせが上限を超えたら古いものから捨てる(mu を持って呼ぶ)。
func (c *coordinator) trimNotes() {
	if over := len(c.notes) - maxNotes; over > 0 {
		c.notes = slices.Delete(c.notes, 0, over)
	}
}

// wake はお知らせを伝えて、コーディネーターに考えさせる。
func (c *coordinator) wake(text string) {
	c.enqueue(turn{text: "[お知らせ] " + text, notice: text})
}

func (c *coordinator) enqueue(t turn) {
	c.mu.Lock()
	c.queue = append(c.queue, t)
	if c.working {
		c.mu.Unlock()
		return
	}
	c.working = true
	c.mu.Unlock()
	c.publishThinking()
	if !c.a.goBackground(c.loop) { // 閉じる途中。伝えていない失敗は、次の起動で伝え直す(recoverRuns)
		c.mu.Lock()
		c.working = false
		c.mu.Unlock()
		c.publishThinking()
	}
}

func (c *coordinator) loop(ctx context.Context) {
	defer c.publishThinking()
	for {
		c.mu.Lock()
		if len(c.queue) == 0 || ctx.Err() != nil {
			c.working = false
			c.mu.Unlock()
			return
		}
		t := c.queue[0]
		c.queue = c.queue[1:]
		notes := c.notes
		c.notes = nil
		c.mu.Unlock()
		if len(notes) > 0 {
			t.text = "[お知らせ]\n- " + strings.Join(notes, "\n- ") + "\n\n" + t.text
		}
		if err := c.run(ctx, t); errors.Is(err, errNoCoordinator) {
			// 答えられないので、添えたお知らせは次に答えるときに添える。
			c.mu.Lock()
			c.notes = append(notes, c.notes...)
			c.trimNotes()
			c.mu.Unlock()
			if t.note != "" {
				c.note(t.note)
			} else {
				if t.notice != "" {
					c.note(t.notice)
				}
				c.a.notify("答えられませんでした: " + err.Error())
			}
		} else if err != nil && ctx.Err() == nil {
			c.a.log.Error("コーディネーターが答えられません", "err", err)
			c.a.notify("答えられませんでした: " + err.Error())
		}
		// アプリを閉じて答えを止めたら、あとのこと(失敗カードなど)はしない(次の起動で伝え直す)。
		if t.after != nil && ctx.Err() == nil {
			t.after()
		}
	}
}

// maxHistory は LLM に渡す会話の長さの上限(発言の数)。超えたら古いものから、利用者の発言の区切りで捨てる。
const maxHistory = 200

func (c *coordinator) run(ctx context.Context, t turn) error {
	ag, err := c.a.agent(ctx, roleCoordinator)
	if err != nil {
		return err
	}
	raw, err := c.a.db.History()
	if err != nil {
		return err
	}
	var history []llm.Message
	for _, r := range raw {
		var m llm.Message
		if err := json.Unmarshal(r, &m); err != nil {
			// ツールの呼び出しと結果の組を壊さないよう、読めない記録より前の会話を捨てる(この回の保存で記録からも消える)。
			c.a.Alert("コーディネーターとの会話の記録を読めないところがあったので、そこまでの会話を捨てました", err)
			history = history[:0]
			continue
		}
		if len(history) == 0 && m.Role != "user" {
			continue // 会話は利用者の発言から始める
		}
		history = append(history, m)
	}
	history = append(history, llm.Message{Role: "user", Text: t.text, Images: t.images})
	history, answer, err := ag.Run(ctx, history)
	if err != nil && ctx.Err() != nil {
		// 終わるときに止めた。それまでのツールの呼び出しは残す(答えられなかったとは知らせない)。
		history = append(history, llm.Message{Role: "assistant", Text: "(アプリを終了したため、答えの途中で止まりました)"})
		if err := c.a.saveHistory(history); err != nil {
			c.a.log.Error("コーディネーターとの会話を保存できません", "err", err)
		}
		return ctx.Err()
	}
	if err != nil {
		// 答えられなかったことを会話に残す(利用者の発言が続かないように。次の回で LLM が気づけるように)。
		history = append(history, llm.Message{Role: "assistant", Text: "(エラーで答えられませんでした: " + err.Error() + ")"})
	}
	if err := c.a.saveHistory(history); err != nil {
		return err
	}
	if err != nil {
		return err
	}
	if answer = strings.TrimSpace(answer); answer != "" {
		return c.a.post(answer)
	}
	return nil
}

func (a *App) saveHistory(history []llm.Message) error {
	if len(history) > maxHistory {
		// 利用者の発言の区切りで切る。上限の中に区切りがなければ、最後の利用者の発言から残す。
		isUser := func(m llm.Message) bool { return m.Role == "user" }
		cut := len(history) - maxHistory
		if i := slices.IndexFunc(history[cut:], isUser); i >= 0 {
			cut += i
		} else {
			cut = max(lastIndexFunc(history[:cut], isUser), 0)
		}
		history = history[cut:]
	}
	raw := make([]json.RawMessage, len(history))
	for i, m := range history {
		m.Images = nil // 画像は記録に残さない(添付はアーティファクトにある)
		raw[i] = mustJSON(m)
	}
	return a.db.SetHistory(raw)
}

// post はコーディネーターの発言をチャットに出す。
func (a *App) post(text string) error { return a.postCard(text, "", "") }

// postCard はカード(kind が空ならふつうの発言)をチャットに出す。
func (a *App) postCard(text, kind, ref string) error {
	if err := a.db.AddChat(&store.ChatMessage{Role: "coordinator", Text: text, CardKind: kind, CardRef: ref}); err != nil {
		return err
	}
	a.bus.Publish(TopicChat, nil)
	return nil
}

type role int

var errNoCoordinator = errors.New("設定画面で、コーディネーターが使う LLM を選んでください")

const (
	roleCoordinator role = iota
	roleInvestigator
)

// agent はコーディネーターか調査セッションのエージェントを作る。
func (a *App) agent(ctx context.Context, r role) (*agent.Agent, error) {
	s, err := a.Settings()
	if err != nil {
		return nil, err
	}
	ref := s.Coordinator
	if r == roleInvestigator && s.Investigator != "" {
		ref = s.Investigator
	}
	if ref == "" {
		return nil, errNoCoordinator
	}
	conn, model, err := ai.SplitModel(ref)
	if err != nil {
		return nil, err
	}
	client, err := ai.Client(newServices(a), conn)
	if err != nil {
		return nil, err
	}
	system := coordinatorPrompt
	if r == roleInvestigator {
		system = investigatorPrompt
	}
	return &agent.Agent{Client: client, Model: model, System: system, Tools: a.tools(r), MaxTurns: 40}, nil
}

const coordinatorPrompt = `あなたは Agentic Andy のコーディネーターです。Agentic Andy は、シナリオ(JSON で書くステップ)をスケジュールや監視フォルダで動かすエージェントです。
利用者の依頼を聞いて、タスク(タイトル・説明文・シナリオ・起動のきっかけ)を作り、直し、実行の記録を調べ、失敗に対応します。

- AI の登録と、読むもの・送るものが変わる変更は、利用者が承認するまで動かない。
- 管理のツールにない操作(ファイル、ブラウザ、MCP、LLM など)は、run_scenario で単発のシナリオを実行して使う。外とつながるものは利用者の承認を待つ。
- 秘密情報(パスワードや API キー)の値をチャットで尋ねたり、シナリオに書いたりしない。request_secret で入力を頼む。値はあなたにも見えない。
- 利用者に伝えるのは、利用者が何かをしなければならないとき(依頼への答え、承認や入力のお願い、失敗への対応)だけにする。実行がうまくいったという報告はしない。
- [お知らせ] は Agentic Andy からの知らせで、利用者の発言ではない。利用者に伝える必要がなければ、何も書かずに終える。
- 答えは日本語で、短く書く。`

const investigatorPrompt = `あなたは Agentic Andy の調査セッションです。タスクの実行が失敗したので、原因を調べて直し方を提案します。
ツールで実行の記録やタスクを読み、必要なら外とつながらない単発のシナリオで確かめてください。承認が要る操作とタスクの変更はできません。
直すかどうかは利用者が決めるので、調べ終えたら原因・確度・直し方の提案を答えます。`

// fixRequest は、利用者が失敗カードで「修正」を選んだときにコーディネーターに伝えること。
func fixRequest(run *store.Run) string {
	return fmt.Sprintf("利用者が、タスク %s の実行 %s(ステップ %s で失敗: %s)について「修正」を選びました。調査結果: %s\n"+
		"update_task でシナリオを直してください。直したバージョンが有効になると、止まったステップから自動で続きます"+
		"(止まったステップとそれを囲むステップの id は変えないこと)。読むもの・送るものが変わる直し方は、利用者の承認のあとで続きます。",
		run.TaskID, run.ID, run.ErrorStep, run.Error, string(run.Investigation))
}

// reportOneShot は、コーディネーターが頼んだ単発実行の結果をコーディネーターに伝える。
func (a *App) reportOneShot(run *store.Run, out engine.Outcome) {
	switch out.Status {
	case engine.Succeeded:
		a.coord.wake(fmt.Sprintf("単発実行 %s が終わりました。出力: %s", run.ID, text.Truncate(string(run.Output), 20000)))
	case engine.Failed:
		a.coord.wake(fmt.Sprintf("単発実行 %s がステップ %s で失敗しました: %s", run.ID, out.Step, out.Error))
	case engine.Canceled:
		a.coord.note(fmt.Sprintf("単発実行 %s は中止されました。", run.ID))
	}
}

// Thinking はコーディネーターが考えている途中か。
func (a *App) Thinking() bool {
	a.coord.mu.Lock()
	defer a.coord.mu.Unlock()
	return a.coord.working
}

// ChatMessages はチャットの発言を古い順に返す。before が 0 でなければ、それより前の limit 件。
func (a *App) ChatMessages(before int64, limit int) ([]*store.ChatMessage, error) {
	return a.db.Chat(before, limit)
}

// ReadArtifact はアーティファクト(チャットの添付など)を読む。
func (a *App) ReadArtifact(name string) ([]byte, error) { return a.db.ArtifactRead(name) }

func lastIndexFunc[T any](s []T, f func(T) bool) int {
	for i := len(s) - 1; i >= 0; i-- {
		if f(s[i]) {
			return i
		}
	}
	return -1
}

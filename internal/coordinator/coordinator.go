// Package coordinator は、利用者とチャットで話すコーディネーター。
// 頼まれたことをタスク(シナリオと起動のきっかけ)の JSON にして下書きに置き、検証の誤りを LLM に返して直させ、
// 通ったものを承認のカードとして利用者に見せる。承認するのは利用者だけで、コーディネーターにはその手段を渡さない。
package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/service"
)

// Kind はカードの種類。
type Kind string

const (
	// KindTask は ID の名前のタスク。承認を待つ下書きがあれば承認のカードになる。
	KindTask Kind = "task"
	// KindRun は ID の実行。
	KindRun Kind = "run"
	// KindSecret は Origin と Name の秘密情報の入力の依頼。
	KindSecret Kind = "secret"
	// KindDeletion は ID の名前のタスクを消すかの確認。消すのは利用者だけ。
	KindDeletion Kind = "deletion"
)

// describe は、LLM に渡す会話に書き添えるカードの説明。知らない種類なら空。
func (r Ref) describe() string {
	switch r.Kind {
	case KindTask:
		return "タスク " + r.ID
	case KindRun:
		return "実行 " + r.ID
	case KindSecret:
		return fmt.Sprintf("秘密情報 %s の %s", r.Origin, r.Name)
	case KindDeletion:
		return "タスク " + r.ID + " を消すかの確認"
	}
	return ""
}

// Ref は発言が指すもの。画面は写しではなく、開くたびに今の状態をカードとして描く。
type Ref struct {
	Kind   Kind   `json:"kind"`
	ID     string `json:"id,omitempty"`
	Origin string `json:"origin,omitempty"`
	Name   string `json:"name,omitempty"`
}

// Message は会話の 1 つの発言。
type Message struct {
	Role llm.Role `json:"role"`
	Text string   `json:"text"`
	Refs []Ref    `json:"refs,omitempty"`
}

// historyLimit は LLM に渡す会話の発言の数の上限。古いものから落とす。
const historyLimit = 100

// Coordinator はコーディネーター。
type Coordinator struct {
	svc     *service.Service
	secrets secrets.Store
	// schema はシステムプロンプトに入れるタスクの JSON Schema。
	schema string
	// mu は 1 度に 1 つの発言にだけ答えるためのもの。会話の順を保つ。
	mu sync.Mutex
}

// New はコーディネーターを作る。LLM には設定 llm の既定のモデルを使う。
func New(svc *service.Service, secrets secrets.Store) *Coordinator {
	schema, _ := json.Marshal(svc.Schema())
	return &Coordinator{svc: svc, secrets: secrets, schema: string(schema)}
}

// Messages は会話の発言を古い順に返す。
func (c *Coordinator) Messages(ctx context.Context) ([]Message, error) {
	bodies, err := c.svc.Chat(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Message, len(bodies))
	for i, b := range bodies {
		if err := json.Unmarshal(b, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Send は利用者の発言に答え、答えを足した会話を返す。
// 答えられなければ、利用者の発言も残さずにエラーを返す(同じ発言を送り直せる)。
func (c *Coordinator) Send(ctx context.Context, text string, refs []Ref) ([]Message, error) {
	if strings.TrimSpace(text) == "" {
		return nil, diag.List{{Path: "/text", Message: "発言が空です"}}
	}
	for i, r := range refs {
		if r.describe() == "" {
			return nil, diag.List{{Path: diag.Pointer("/refs", i, "kind"), Message: "task・run・secret・deletion のどれか"}}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	history, err := c.Messages(ctx)
	if err != nil {
		return nil, err
	}
	user := Message{Role: llm.User, Text: text, Refs: refs}
	turns := make([]llm.Turn, 0, historyLimit)
	for _, m := range append(history[max(0, len(history)+1-historyLimit):], user) {
		turns = append(turns, turn(m))
	}
	settings, err := c.svc.Settings(ctx)
	if err != nil {
		return nil, err
	}
	t := &turnState{svc: c.svc}
	agent := llm.Agent{Settings: settings, Secrets: c.secrets}
	answer, err := agent.Run(ctx, c.system(), turns, t.tools())
	if err != nil {
		return nil, fmt.Errorf("コーディネーターが答えられませんでした: %w", err)
	}
	reply := Message{Role: llm.Assistant, Text: answer, Refs: t.refs}
	if err := c.add(ctx, user, reply); err != nil {
		return nil, err
	}
	return append(history, user, reply), nil
}

// Post はコーディネーターからの知らせ(実行の失敗の調査結果など)を会話に足す。
// 答えている途中の発言を待たない(その発言と答えは、知らせの後ろに入る)。
func (c *Coordinator) Post(ctx context.Context, text string, refs []Ref) error {
	return c.add(ctx, Message{Role: llm.Assistant, Text: text, Refs: refs})
}

func (c *Coordinator) add(ctx context.Context, messages ...Message) error {
	bodies := make([]json.RawMessage, len(messages))
	for i, m := range messages {
		b, err := json.Marshal(m)
		if err != nil {
			return err
		}
		bodies[i] = b
	}
	return c.svc.AddChat(ctx, bodies...)
}

// turn は発言を LLM に渡す形にする。指すものは本文の後ろに書き添える。
func turn(m Message) llm.Turn {
	text := m.Text
	if len(m.Refs) > 0 {
		refs := make([]string, len(m.Refs))
		for i, r := range m.Refs {
			refs[i] = r.describe()
		}
		text += "\n\n(添えたカード: " + strings.Join(refs, "、") + ")"
	}
	return llm.Turn{Role: m.Role, Text: text}
}

// turnState は 1 回の答えの間に、ツールが添えたカード。
type turnState struct {
	svc  *service.Service
	refs []Ref
}

func (t *turnState) attach(r Ref) {
	if !slices.Contains(t.refs, r) {
		t.refs = append(t.refs, r)
	}
}

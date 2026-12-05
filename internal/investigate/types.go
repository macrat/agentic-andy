// Package investigate は、失敗した実行の原因を LLM に調べさせ、直し方を出させる調査セッション。
package investigate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// Input は調査の材料。
type Input struct {
	Task string
	// Scenario と Params は、失敗した実行が始めたときのシナリオと引数の写し。
	Scenario json.RawMessage
	Params   json.RawMessage
	// Error は実行のエラー({path, message, key})。path はシナリオの中で止まったステップの位置。
	Error json.RawMessage
	// Journal は実行の記録(ステップごとの結果)。
	Journal map[string]json.RawMessage
	// Events は実行の経過を古い順に並べたもの。
	Events []json.RawMessage
	// Pages は失敗したときに開いていたものの様子(ブラウザのページなど)。
	Pages map[string]string
	// Files は実行の作業フォルダ。なければ nil。
	Files fs.FS
	// Current は今の承認済みのタスク({trigger?, scenario})。消されていれば nil で、直したタスクは出せない。
	Current json.RawMessage
	// Schema はタスクの JSON Schema。
	Schema map[string]any
	// Check は直したタスクの JSON を、登録するときと同じように確かめる。
	Check func(task []byte) error
	// Settings は設定。LLM の接続先を読む。
	Settings map[string]json.RawMessage
}

// Action は、調査が勧める次の手。
type Action string

const (
	// Edit は、タスクを直せば直る。Report.Proposal に直したタスクがある。
	Edit Action = "edit"
	// Retry は、一時的な失敗なので、そのまま続きから動かし直せば済む見込み。
	Retry Action = "retry"
	// Manual は、人が何かをする必要がある(秘密情報や設定を入れる、サイトの側の問題を確かめる、動いたか分からない操作に答えるなど)。
	Manual Action = "manual"
)

// Report は調査の結果。
type Report struct {
	// Cause は失敗の原因。
	Cause string `json:"cause"`
	// Fix は直し方。人が読む文章。
	Fix    string `json:"fix"`
	Action Action `json:"action"`
	// Proposal は直したタスク({trigger?, scenario})。Action が Edit のときだけある。
	Proposal json.RawMessage `json:"proposal,omitempty"`
}

// Validate は結果を確かめて整える。edit なら current(今の承認済みのタスク)があり、直したタスクが check を通ること。
// edit でなければ直したタスクを捨てる。
func (r *Report) Validate(current json.RawMessage, check func(task []byte) error) error {
	r.Cause, r.Fix = strings.TrimSpace(r.Cause), strings.TrimSpace(r.Fix)
	if r.Cause == "" || r.Fix == "" {
		return errors.New("cause と fix を書いてください")
	}
	switch r.Action {
	case Edit:
		if current == nil {
			return errors.New("タスクが消されているので edit にはできません。manual か retry にしてください")
		}
		if len(r.Proposal) == 0 || string(r.Proposal) == "null" {
			return errors.New("edit なら proposal に直したタスク全体を入れてください")
		}
		if err := check(r.Proposal); err != nil {
			return fmt.Errorf("直したタスクに誤りがあります(位置はタスクの JSON の中): %w", err)
		}
	case Retry, Manual:
		r.Proposal = nil
	default:
		return errors.New("action は edit・retry・manual のどれか")
	}
	return nil
}

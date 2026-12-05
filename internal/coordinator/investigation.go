package coordinator

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/service"
	"github.com/macrat/agentic-andy/internal/store"
)

// Announcement は、失敗した実行の調査の結果を、どうするかを聞くコーディネーターの発言にする。実行のカードを添える。
// service.Options.Announce に渡す。
func Announcement(v service.Investigation) (json.RawMessage, error) {
	return json.Marshal(Message{Role: llm.Assistant, Text: investigationText(v), Refs: []Ref{{Kind: KindRun, ID: v.Run}}})
}

// Report は、自動の起動で始めたタスク task の実行 run が終わり切ったことを、結果を知らせるコーディネーターの発言にする。
// 実行のカードを添える。service.Options.Report に渡す。
func Report(task, run string) (json.RawMessage, error) {
	return json.Marshal(Message{Role: llm.Assistant, Text: fmt.Sprintf("タスク %s が終わりました。", task), Refs: []Ref{{Kind: KindRun, ID: run}}})
}

func investigationText(v service.Investigation) string {
	var b strings.Builder
	if v.RepeatOf != "" {
		fmt.Fprintf(&b, "タスク %s が、前と同じところで同じように失敗しました。前に調べた結果です。\n\n", v.Task)
	} else {
		fmt.Fprintf(&b, "タスク %s が失敗しました。\n\n", v.Task)
	}
	if v.State != store.InvestigationDone {
		fmt.Fprintf(&b, "原因を調べられませんでした(%s)。直してほしいときは、そう言ってください。", v.Error)
		return b.String()
	}
	fmt.Fprintf(&b, "原因: %s\n\n%s\n\n", v.Cause, v.Fix)
	switch v.Action {
	case investigate.Edit:
		b.WriteString("直した版を下書きにしてよければ「直して」と言ってください。動く前に、承認のカードで確かめられます。")
	case investigate.Retry:
		b.WriteString("このまま続きから動かし直してよければ「動かし直して」と言ってください。")
	default:
		b.WriteString("済んだら「動かし直して」と言ってください。")
	}
	return b.String()
}

package app

import (
	"fmt"
	"strings"

	"github.com/macrat/agentic-andy/internal/scenario"
)

// EndpointLabel は読み先・送り先の名前を、利用者に分かる言葉にする。
func EndpointLabel(name string) string {
	kind, rest, _ := strings.Cut(name, ":")
	switch kind {
	case "llm":
		return "LLM(接続 " + rest + ")"
	case "mcp":
		return "MCP サーバー " + rest
	case "folder":
		return "監視フォルダ " + rest
	case "secret":
		return "秘密情報 " + rest
	}
	switch name {
	case scenario.SrcFile:
		return "作業フォルダのファイル"
	case scenario.SrcStore:
		return "データストア"
	case scenario.SrcArtifact:
		return "アーティファクト"
	case scenario.SrcTime:
		return "現在時刻"
	case scenario.SrcTrigger:
		return "起動のきっかけ"
	case scenario.DestJev:
		return "Jev(TypeSafe AI)"
	}
	return name
}

var perLabel = map[string]string{"hour": "1 時間", "day": "1 日", "week": "1 週間"}

// DescribeReport は承認で示す内容(読むもの・送るもの・秘密情報・送信の上限・起動のきっかけ)を文章にする(CLI で確認を求めるときに使う)。
func DescribeReport(r *scenario.Report, triggers []Trigger) string {
	var b strings.Builder
	b.WriteString("読むもの:\n")
	if len(r.Reads) == 0 {
		b.WriteString("  なし\n")
	}
	for _, rd := range r.Reads {
		fmt.Fprintf(&b, "  - %s: %s\n", EndpointLabel(rd.Source), rd.Type)
	}
	b.WriteString("送り先と送るもの:\n")
	if len(r.Sends) == 0 {
		b.WriteString("  なし\n")
	}
	for _, s := range r.Sends {
		fmt.Fprintf(&b, "  - %s\n", EndpointLabel(s.Dest))
		for _, d := range s.Data {
			from := make([]string, len(d.Sources))
			for i, src := range d.Sources {
				from[i] = EndpointLabel(src)
			}
			if len(from) == 0 {
				from = []string{"シナリオに書いた値"}
			}
			fmt.Fprintf(&b, "      %s(出どころ: %s)\n", d.Type, strings.Join(from, "、"))
		}
	}
	if len(r.Secrets) > 0 {
		b.WriteString("使う秘密情報:\n")
		for _, s := range r.Secrets {
			fmt.Fprintf(&b, "  - %s の %s\n", s.Origin, s.Name)
		}
	}
	if len(r.Limits) > 0 {
		b.WriteString("送信の上限:\n")
		for _, l := range r.Limits {
			fmt.Fprintf(&b, "  - 手順 %s(%s): %s に %d 回まで\n", l.Step, l.Op, perLabel[l.Per], l.Max)
		}
	}
	if len(triggers) > 0 {
		b.WriteString("起動のきっかけ:\n")
		for _, t := range triggers {
			if t.Type == TriggerSchedule {
				fmt.Fprintf(&b, "  - スケジュール %s\n", t.Cron)
			} else {
				fmt.Fprintf(&b, "  - 監視フォルダ %s\n", t.Folder)
			}
		}
	}
	return b.String()
}

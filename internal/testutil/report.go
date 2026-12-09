package testutil

import "github.com/macrat/agentic-andy/internal/scenario"

// Dests は静的チェックの結果の送り先の一覧。
func Dests(r *scenario.Report) []string {
	var ds []string
	for _, s := range r.Sends {
		ds = append(ds, s.Dest)
	}
	return ds
}

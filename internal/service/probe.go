package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// probeTimeout は、Probe で動かす 1 回の上限の時間。
const probeTimeout = 5 * time.Minute

// ProbeResult は、タスクを下書きにせずに試しに動かした結果。
type ProbeResult struct {
	Output json.RawMessage `json:"output,omitempty"`
	Error  *RunError       `json:"error,omitempty"`
	// Pages は、終わったときに開いていたもの(ブラウザのページの URL と、セレクタを考えるために整えた HTML)。
	Pages map[string]string `json:"pages,omitempty"`
}

// Probe は、タスクの JSON raw を、下書きにも実行の一覧にも残さずに試しと同じ決まりで動かし(送信や保存はしない)、
// 終わるのを待って、出力と、終わったときに開いていたページの様子を返す。
// コーディネーターがタスクを作る途中で、サイトを調べてセレクタを決めるのに使う。誤りは diag.List で返す。
func (s *Service) Probe(ctx context.Context, name string, raw []byte, params map[string]any) (ProbeResult, error) {
	var out ProbeResult
	if !scenario.NameRe.MatchString(name) {
		return out, diag.List{{Path: "/name", Message: "タスクの名前は小文字・数字・ハイフン: " + name}}
	}
	t, err := scenario.LoadTask(raw, s.catalog)
	if err != nil {
		return out, err
	}
	r, err := newRunOf(t, name, "", params, store.Trial)
	if err != nil {
		return out, err
	}
	// 保存しないので、実行の一覧にも経過にも出ない。作業フォルダとブラウザの状態は終わったら消す
	defer func() {
		if err := s.removeFiles(r.ID); err != nil {
			s.log.Warn("調べるために動かした実行の作業フォルダを消せません", "run", r.ID, "error", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	output, pages, err := s.execute(ctx, r, &memoryRecord{}, true)
	out.Pages = pages
	if err != nil {
		re := runError(err)
		out.Error = &re
		return out, nil
	}
	out.Output, err = json.Marshal(output)
	return out, err
}

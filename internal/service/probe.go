package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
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
	r, err := newRunOf(t, name, "probe-"+rand.Text(), params, trial)
	if err != nil {
		return out, err
	}
	if err := s.store.CreateRun(ctx, r); err != nil {
		return out, err
	}
	bg := context.WithoutCancel(ctx)
	defer func() {
		// 一覧に残さない。止まった状態にしてから消す
		err := errors.Join(s.store.Transition(bg, r.ID, []store.State{store.Running}, store.Cancelled, nil, nil), s.deleteRun(bg, r.ID))
		if err != nil {
			s.log.Warn("調べるために動かした実行を消せません", "run", r.ID, "error", err)
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if err := s.acquire(ctx); err != nil {
		return out, err
	}
	output, pages, err := s.execute(ctx, r, true)
	s.release()
	out.Pages = pages
	if err != nil {
		re := runError(err)
		out.Error = &re
		return out, nil
	}
	out.Output, err = json.Marshal(output)
	return out, err
}

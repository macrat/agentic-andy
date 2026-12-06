package app

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/ops/ai"
)

// ModelsArgs はモデルの一覧の引数。
type ModelsArgs struct {
	Query string `json:"query,omitempty" jsonschema:"探す語(空白で区切ると、すべてを含むもの)。空ならすべて"`
}

// Models は、llm.chat の model に書ける "接続先の名前/モデル名" のうち、query の語をすべて含むものを返す。
// 設定の LLM の接続先ごとに、接続先に問い合わせる。一覧を返さない接続先は、使えるモデルがないものとして扱う。
func (a *App) Models(ctx context.Context, query string) ([]string, error) {
	s, err := a.Settings()
	if err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(query))
	svc := newServices(a)
	found := make([][]string, len(s.Connections))
	var wg sync.WaitGroup
	for i, c := range s.Connections {
		if c.Provider == ai.ProviderJev {
			continue
		}
		wg.Go(func() {
			client, err := ai.Client(svc, c.Name)
			if err != nil {
				return
			}
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			names, err := client.Models(ctx)
			if err != nil {
				a.log.Warn("接続先のモデルの一覧を読めません", "connection", c.Name, "err", err)
				return
			}
			for _, n := range names {
				ref := c.Name + "/" + n
				if containsAll(strings.ToLower(ref), words) {
					found[i] = append(found[i], ref)
				}
			}
		})
	}
	wg.Wait()
	return append([]string{}, slices.Concat(found...)...), nil
}

func containsAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

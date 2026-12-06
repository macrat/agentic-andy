package app

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/ops/ai"
)

// ConnectionModels は、接続先で使えるモデル。Models の要素は llm.chat の model にそのまま書ける。
type ConnectionModels struct {
	Connection string   `json:"connection"`
	Provider   string   `json:"provider"`
	Models     []string `json:"models"`          // "接続先の名前/モデル名"
	Error      string   `json:"error,omitempty"` // 一覧を取れなかった理由
}

// ModelsArgs はモデルの一覧の引数。
type ModelsArgs struct {
	Query string `json:"query,omitempty" jsonschema:"探す語(空白で区切ると、すべてを含むもの)。空ならすべて"`
}

// Models は、設定の LLM の接続先ごとに、接続先に問い合わせて使えるモデルを返す。
// query の語をすべて含む "接続先の名前/モデル名" だけを返し、当てはまるもののない接続先は省く。
func (a *App) Models(ctx context.Context, query string) ([]ConnectionModels, error) {
	s, err := a.Settings()
	if err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(query))
	svc := newServices(a)
	out := make([]ConnectionModels, len(s.Connections))
	var wg sync.WaitGroup
	for i, c := range s.Connections {
		if c.Provider == ai.ProviderJev {
			continue
		}
		wg.Go(func() {
			cm := ConnectionModels{Connection: c.Name, Provider: c.Provider, Models: []string{}}
			defer func() { out[i] = cm }()
			client, err := ai.Client(svc, c.Name)
			if err != nil {
				cm.Error = err.Error()
				return
			}
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			names, err := client.Models(ctx)
			if err != nil {
				cm.Error = err.Error()
				return
			}
			for _, n := range names {
				ref := c.Name + "/" + n
				if containsAll(strings.ToLower(ref), words) {
					cm.Models = append(cm.Models, ref)
				}
			}
		})
	}
	wg.Wait()
	list := []ConnectionModels{}
	for _, cm := range out {
		if cm.Connection != "" && (len(cm.Models) > 0 || cm.Error != "") {
			list = append(list, cm)
		}
	}
	return list, nil
}

func containsAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

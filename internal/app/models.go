package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/ops/ai"
)

// ModelsArgs はモデルの一覧の引数。
type ModelsArgs struct {
	Query string `json:"query,omitempty" jsonschema:"絞り込むキーワード(空白で区切ると、すべてを含むもの)。空ならすべて"`
}

// Models は、llm.chat の model に書ける "接続先の名前/モデル名" のうち、query の語をすべて含むものを返す。
// 設定の LLM の接続先ごとに、接続先に問い合わせる。一覧を返さない接続先は、使えるモデルがないものとして扱う。
func (a *App) Models(ctx context.Context, query string) ([]string, error) {
	s, err := a.Settings()
	if err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(query))
	found := make([][]string, len(s.Connections))
	var wg sync.WaitGroup
	for i, c := range s.Connections {
		if c.Provider == ai.ProviderJev {
			continue
		}
		wg.Go(func() {
			names, err := a.connectionModels(ctx, c.Name)
			if err != nil {
				// 接続先につながらないことは、設定を保存したときに利用者に示している(CheckConnections)。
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

func (a *App) connectionModels(ctx context.Context, name string) ([]string, error) {
	client, err := ai.Client(newServices(a), name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return client.Models(ctx)
}

// CheckConnections は、LLM の接続先 names に問い合わせて、つながらないものをエラーにする。
// 設定を保存したときに、URL や API キーがまちがっていることを利用者に示すのに使う。
func (a *App) CheckConnections(ctx context.Context, names []string) error {
	s, err := a.Settings()
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range s.Connections {
		if c.Provider == ai.ProviderJev || !slices.Contains(names, c.Name) {
			continue
		}
		if _, err := a.connectionModels(ctx, c.Name); err != nil {
			errs = append(errs, fmt.Errorf("接続 %s につながりません(URL と API キーを確かめてください): %w", c.Name, err))
		}
	}
	return errors.Join(errs...)
}

func containsAll(s string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(s, w) {
			return false
		}
	}
	return true
}

package investigate

// 一時的なもの: internal/ops/llm に llm.Agent が入ったら消して、それに置き換える。

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/macrat/agentic-andy/internal/secrets"
)

type shimTurn struct{ Role, Text string }

type shimTool struct {
	Name, Description string
	Schema            map[string]any
	Run               func(ctx context.Context, args json.RawMessage) (any, error)
}

type shimAgent struct {
	Settings map[string]json.RawMessage
	Secrets  secrets.Store
}

var shimLoop func(ctx context.Context, system string, history []shimTurn, tools []shimTool) (string, error)

func (a shimAgent) Run(ctx context.Context, system string, history []shimTurn, tools []shimTool) (string, error) {
	if shimLoop == nil {
		return "", errors.New("LLM のツール付きループがまだありません")
	}
	return shimLoop(ctx, system, history, tools)
}

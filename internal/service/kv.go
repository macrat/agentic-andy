package service

import (
	"context"
	"encoding/json"
)

// values は、タスクや実行をまたいで共有する値の置き場。
type values struct{ s *Service }

func (v values) Get(ctx context.Context, store, key string) (any, bool, error) {
	raw, ok, err := v.s.store.GetValue(ctx, store, key)
	if !ok || err != nil {
		return nil, false, err
	}
	var out any
	return out, true, json.Unmarshal(raw, &out)
}

func (v values) Set(ctx context.Context, store, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return v.s.store.SetValue(ctx, store, key, raw)
}

func (v values) Delete(ctx context.Context, store, key string) error {
	return v.s.store.DeleteValue(ctx, store, key)
}

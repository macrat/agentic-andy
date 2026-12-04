package service

import (
	"context"
	"encoding/json"
	"time"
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

// Value は共有する値の 1 件。
type Value struct {
	Store   string          `json:"store"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
	Updated time.Time       `json:"updatedAt"`
}

// Values は共有する値を置き場とキーの順に返す。store が空でなければ、その置き場だけ。
func (s *Service) Values(ctx context.Context, store string) ([]Value, error) {
	list, err := s.store.Values(ctx, store)
	if err != nil {
		return nil, err
	}
	out := make([]Value, len(list))
	for i, e := range list {
		out[i] = Value(e)
	}
	return out, nil
}

// SetValue は共有する値を置く。人やコーディネーターが状態を直すのに使う。
func (s *Service) SetValue(ctx context.Context, store, key string, value any) error {
	return values{s}.Set(ctx, store, key, value)
}

// DeleteValue は共有する値を消す。
func (s *Service) DeleteValue(ctx context.Context, store, key string) error {
	return s.store.DeleteValue(ctx, store, key)
}

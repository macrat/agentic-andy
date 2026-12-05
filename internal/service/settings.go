package service

import (
	"context"
	"encoding/json"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/origin"
	"github.com/macrat/agentic-andy/internal/store"
)

// secretOrigin は秘密情報の入力先を、保管庫と同じ形のオリジンにする。
func secretOrigin(raw string) (string, error) {
	o, err := origin.Of(raw)
	if err != nil {
		return "", diag.List{{Path: "/origin", Message: err.Error()}}
	}
	return o, nil
}

// SetSecret は秘密情報を、入力先のオリジンと名前で保管庫に置き、登録したことを覚える。
func (s *Service) SetSecret(ctx context.Context, rawOrigin, name, value string) error {
	o, err := secretOrigin(rawOrigin)
	if err != nil {
		return err
	}
	if err := s.secrets.Set(ctx, o, name, value); err != nil {
		return err
	}
	return s.store.AddSecretName(ctx, store.SecretName{Origin: o, Name: name})
}

// DeleteSecret は秘密情報を消し、登録したことを忘れる。
func (s *Service) DeleteSecret(ctx context.Context, rawOrigin, name string) error {
	o, err := secretOrigin(rawOrigin)
	if err != nil {
		return err
	}
	if err := s.secrets.Delete(ctx, o, name); err != nil {
		return err
	}
	return s.store.DeleteSecretName(ctx, store.SecretName{Origin: o, Name: name})
}

// Secrets は登録した秘密情報のオリジンと名前を返す。値は返さない。
func (s *Service) Secrets(ctx context.Context) ([]store.SecretName, error) {
	return s.store.SecretNames(ctx)
}

// Settings は設定を返す。
func (s *Service) Settings(ctx context.Context) (map[string]json.RawMessage, error) {
	return s.store.Settings(ctx)
}

// SettingsSchema は設定の JSON Schema。
func (s *Service) SettingsSchema() map[string]any { return s.catalog.SettingsSchema() }

// PutSettings は設定を検証して置き換える。誤りは diag.List で返す。
func (s *Service) PutSettings(ctx context.Context, settings map[string]json.RawMessage) error {
	if errs := s.catalog.CheckSettings(settings); len(errs) > 0 {
		return errs
	}
	return s.store.PutSettings(ctx, settings)
}

// Chat はコーディネーターとの会話の発言を古い順に返す。
func (s *Service) Chat(ctx context.Context) ([]json.RawMessage, error) { return s.store.Chat(ctx) }

// AddChat はコーディネーターとの会話に発言を順に足す。すべて足すか、何も足さない。
func (s *Service) AddChat(ctx context.Context, bodies ...json.RawMessage) error {
	return s.store.AddChat(ctx, bodies...)
}

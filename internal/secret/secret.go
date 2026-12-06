// Package secret は秘密情報の値を OS のキーチェーンに保存する。値は書き込めるが、
// 読み出すのはシナリオの実行と LLM の接続だけで、画面・CLI・MCP・AI には出さない。
package secret

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/zalando/go-keyring"
)

// Store は秘密情報の保存先。
type Store interface {
	Get(account string) (string, error)
	Set(account, value string) error
	Delete(account string) error
}

// ErrNotFound は値がないときのエラー。
var ErrNotFound = errors.New("秘密情報がありません")

// Keychain は OS のキーチェーン(Windows の資格情報マネージャー、macOS のキーチェーン、Linux の Secret Service)。
// データフォルダごとに別のサービス名を使い、別のデータフォルダの値と混ざらないようにする。
type Keychain struct{ service string }

func NewKeychain(dataDir string) *Keychain {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = dataDir
	}
	h := sha256.Sum256([]byte(abs))
	return &Keychain{service: "AgenticAndy-" + hex.EncodeToString(h[:6])}
}

func (k *Keychain) Get(account string) (string, error) {
	v, err := keyring.Get(k.service, account)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("OS のキーチェーンを読めません: %w", err)
	}
	return v, nil
}

func (k *Keychain) Set(account, value string) error {
	if err := keyring.Set(k.service, account, value); err != nil {
		return fmt.Errorf("OS のキーチェーンに保存できません: %w", err)
	}
	return nil
}

func (k *Keychain) Delete(account string) error {
	err := keyring.Delete(k.service, account)
	if err != nil && !errors.Is(err, keyring.ErrNotFound) {
		return fmt.Errorf("OS のキーチェーンから消せません: %w", err)
	}
	return nil
}

// Memory はメモリの中だけの Store(テスト用)。
type Memory struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *Memory) Get(account string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[account]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (s *Memory) Set(account, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]string{}
	}
	s.m[account] = value
	return nil
}

func (s *Memory) Delete(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, account)
	return nil
}

// Account は秘密情報のアカウント名。
func Account(origin, name string) string { return origin + " " + name }

// ConnectionAccount は LLM や Jev の接続先の API キーのアカウント名。
func ConnectionAccount(name string) string { return "connection:" + name }

// Package testutil はテストで使う、メモリの中だけで動く部品。
package testutil

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
)

// Services は engine.Services をメモリの中で実装する。
type Services struct {
	mu          sync.Mutex
	Secrets     map[string]string // "origin name" → 値
	Store       map[string]any
	Artifacts   map[string][]byte
	Connections map[string]*engine.Connection
	Chat        []string // PostChat で出したメッセージ
}

func NewServices() *Services {
	return &Services{Secrets: map[string]string{}, Store: map[string]any{}, Artifacts: map[string][]byte{},
		Connections: map[string]*engine.Connection{}}
}

func (s *Services) Secret(origin, name string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Secrets[origin+" "+name]
	if !ok {
		return "", fmt.Errorf("秘密情報 %s %s がありません", origin, name)
	}
	return v, nil
}

func (s *Services) StoreGet(key string) (any, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Store[key]
	return v, ok, nil
}

func (s *Services) StoreSet(key string, value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Store[key] = value
	return nil
}

func (s *Services) StoreDelete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.Store, key)
	return nil
}

func (s *Services) StoreList(prefix string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []string
	for k := range s.Store {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func (s *Services) ArtifactSave(name string, data []byte, taskID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Artifacts[name] = data
	return nil
}

func (s *Services) ArtifactRead(name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.Artifacts[name]
	if !ok {
		return nil, errors.New("アーティファクトがありません")
	}
	return d, nil
}

func (s *Services) ArtifactList(prefix string) ([]engine.ArtifactInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []engine.ArtifactInfo
	for k, v := range s.Artifacts {
		if strings.HasPrefix(k, prefix) {
			out = append(out, engine.ArtifactInfo{Name: k, Size: int64(len(v)), SavedAt: time.Now()})
		}
	}
	return out, nil
}

func (s *Services) Connection(name string) (*engine.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.Connections[name]
	if !ok {
		return nil, fmt.Errorf("接続先 %s がありません", name)
	}
	return c, nil
}

func (s *Services) PostChat(taskID, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Chat = append(s.Chat, text)
	return nil
}

// Package secrets は、秘密情報を入力先のオリジンと名前で保管する。登録したオリジン以外では引けない。
package secrets

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"

	"github.com/zalando/go-keyring"
)

// Store は秘密情報の保管庫。
type Store interface {
	Get(ctx context.Context, origin, name string) (string, error)
	Set(ctx context.Context, origin, name, value string) error
	Delete(ctx context.Context, origin, name string) error
}

// ErrNotFound は秘密情報がないこと。
var ErrNotFound = errors.New("秘密情報がありません")

// Origin は URL のオリジン(scheme://host[:port])を返す。オリジンを持たない URL は誤り。
func Origin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return "", fmt.Errorf("オリジンがありません: %s", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

func account(origin, name string) (string, error) {
	o, err := Origin(origin)
	if err != nil {
		return "", err
	}
	if name == "" {
		return "", errors.New("秘密情報の名前が空です")
	}
	return name + "@" + o, nil
}

const service = "agentic-andy"

// Keyring は OS のキーチェーン(Windows の資格情報マネージャー、macOS のキーチェーン、Linux の Secret Service)。
type Keyring struct{}

func (Keyring) Get(_ context.Context, origin, name string) (string, error) {
	a, err := account(origin, name)
	if err != nil {
		return "", err
	}
	v, err := keyring.Get(service, a)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", fmt.Errorf("%s の %s: %w", origin, name, ErrNotFound)
	}
	return v, err
}

func (Keyring) Set(_ context.Context, origin, name, value string) error {
	a, err := account(origin, name)
	if err != nil {
		return err
	}
	return keyring.Set(service, a, value)
}

func (Keyring) Delete(_ context.Context, origin, name string) error {
	a, err := account(origin, name)
	if err != nil {
		return err
	}
	err = keyring.Delete(service, a)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// Memory はメモリに置く保管庫。テストに使う。
type Memory struct {
	mu     sync.Mutex
	values map[string]string
}

func (m *Memory) Get(_ context.Context, origin, name string) (string, error) {
	a, err := account(origin, name)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.values[a]
	if !ok {
		return "", fmt.Errorf("%s の %s: %w", origin, name, ErrNotFound)
	}
	return v, nil
}

func (m *Memory) Set(_ context.Context, origin, name, value string) error {
	a, err := account(origin, name)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[string]string{}
	}
	m.values[a] = value
	return nil
}

func (m *Memory) Delete(_ context.Context, origin, name string) error {
	a, err := account(origin, name)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values, a)
	return nil
}

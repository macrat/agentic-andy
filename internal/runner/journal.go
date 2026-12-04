package runner

import (
	"encoding/json"
	"sync"
)

// MemoryJournal はメモリに置く記録。テストに使う。
type MemoryJournal struct {
	mu      sync.Mutex
	Entries map[string]json.RawMessage
}

func (m *MemoryJournal) Get(key string) (json.RawMessage, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.Entries[key]
	return v, ok, nil
}

func (m *MemoryJournal) Put(key string, value json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Entries == nil {
		m.Entries = map[string]json.RawMessage{}
	}
	m.Entries[key] = value
	return nil
}

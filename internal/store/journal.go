package store

import (
	"context"
	"encoding/json"
	"maps"
	"sync"
)

// Journal は実行の記録。開いたときにすべて読み、読むのはメモリから、書くのは保存先とメモリの両方に行う。
type Journal struct {
	s       *Store
	run     string
	mu      sync.Mutex
	entries map[string]json.RawMessage
}

// OpenJournal は実行 run の記録を開く。
func (s *Store) OpenJournal(ctx context.Context, run string) (*Journal, error) {
	entries, err := s.queryMap(ctx, `SELECT key, value FROM journal WHERE run_id = ?`, run)
	if err != nil {
		return nil, err
	}
	return &Journal{s: s, run: run, entries: entries}, nil
}

func (j *Journal) Get(key string) (json.RawMessage, bool, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	v, ok := j.entries[key]
	return v, ok, nil
}

func (j *Journal) Put(key string, value json.RawMessage) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.s.db.Exec(
		`INSERT INTO journal (run_id, key, value) VALUES (?, ?, ?) ON CONFLICT (run_id, key) DO UPDATE SET value = excluded.value`,
		j.run, key, string(value)); err != nil {
		return err
	}
	j.entries[key] = value
	return nil
}

// Entries は記録のすべての写しを返す。
func (j *Journal) Entries() map[string]json.RawMessage {
	j.mu.Lock()
	defer j.mu.Unlock()
	return maps.Clone(j.entries)
}

package app

import "sync"

// 画面に変化を伝える話題。
const (
	TopicTasks    = "tasks"
	TopicRuns     = "runs"   // 実行の状態が変わった(data は実行の ID)
	TopicRunLog   = "runlog" // 実行の記録が増えた(data は実行の ID)
	TopicChat     = "chat"
	TopicSettings = "settings"
	TopicThinking = "thinking"
	TopicAlerts   = "alerts" // チャットに出せない知らせが増えた(data は増えた知らせ)か、閉じられた(data は nil)
)

// Bus は変化を画面に伝える。
type Bus struct {
	mu   sync.Mutex
	subs map[int]func(topic string, data any)
	next int
}

// Subscribe は変化を受け取る関数を登録し、登録を外す関数を返す。
func (b *Bus) Subscribe(fn func(topic string, data any)) func() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs == nil {
		b.subs = map[int]func(string, any){}
	}
	id := b.next
	b.next++
	b.subs[id] = fn
	return func() {
		b.mu.Lock()
		delete(b.subs, id)
		b.mu.Unlock()
	}
}

// Publish は変化を、登録したすべての関数に伝える。
func (b *Bus) Publish(topic string, data any) {
	b.mu.Lock()
	fns := make([]func(string, any), 0, len(b.subs))
	for _, fn := range b.subs {
		fns = append(fns, fn)
	}
	b.mu.Unlock()
	for _, fn := range fns {
		fn(topic, data)
	}
}

// Subscribe は変化を受け取る関数を登録し、登録を外す関数を返す。
func (a *App) Subscribe(fn func(topic string, data any)) func() { return a.bus.Subscribe(fn) }

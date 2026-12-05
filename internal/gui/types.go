package gui

import "context"

// Scheduler はトレイから切り替える自動の起動の一時停止。
type Scheduler interface {
	SchedulerPaused() bool
	SetSchedulerPaused(ctx context.Context, paused bool) error
	// Subscribe は一時停止が切り替わったことを知らせる。ほかの知らせが混じってもよい。
	Subscribe() (notify <-chan struct{}, cancel func())
}

// Notice は OS の通知。押すと窓を出して、画面の Path(/tasks/名前 など)を開く。
type Notice struct {
	// ID は通知を見分ける。同じ ID の通知は置き換わることがある。
	ID    string
	Title string
	Body  string
	Path  string
}

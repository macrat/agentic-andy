package gui

import "context"

// Scheduler はトレイから切り替える自動の起動の一時停止。
type Scheduler interface {
	SchedulerPaused() bool
	SetSchedulerPaused(ctx context.Context, paused bool) error
	// Subscribe は一時停止が切り替わったことを知らせる。ほかの知らせが混じってもよい。
	Subscribe() (notify <-chan struct{}, cancel func())
}

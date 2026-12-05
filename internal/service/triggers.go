package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
	"github.com/robfig/cron/v3"
)

// triggerSet は承認済みのタスクの自動の起動。
type triggerSet struct {
	// mu は起動の設定を 1 つずつにする。設定し直す間に同じタスクの起動が重ならないよう、止まるまで待つ間も持つ。
	mu sync.Mutex
	// stops はタスクごとの、自動の起動を止める関数。
	stops map[string]func()
	cron  *cron.Cron
	// paused なら、すべてのタスクの自動の起動を一時停止している。
	paused atomic.Bool
	// interval は見張るフォルダのファイルを数える間隔。
	interval time.Duration
}

func newTriggerSet(interval time.Duration) triggerSet {
	return triggerSet{stops: map[string]func(){}, cron: cron.New(cron.WithParser(scenario.CronParser)), interval: interval}
}

// schedule は承認済みのタスクの自動の起動を設定し直す。
// reset なら、見張るフォルダに今あるファイルでは起動しない。そうでなければ、止まっている間に置かれたファイルでも起動する。
func (s *Service) schedule(d store.Document, reset bool) {
	s.triggers.mu.Lock()
	defer s.triggers.mu.Unlock()
	s.stopTrigger(d.Name)
	t, err := s.load(d)
	if err != nil {
		s.log.Error("承認済みのタスクが読めません", "task", d.Name, "error", err)
		return
	}
	watching := d.Enabled && t.Trigger != nil && t.Trigger.Watch != nil
	if reset && !watching {
		if err := s.store.ResetWatchedFiles(s.ctx, d.Name, nil); err != nil {
			s.log.Error("見張るファイルの記録を消せません", "task", d.Name, "error", err)
		}
	}
	if !d.Enabled || t.Trigger == nil {
		return
	}
	name := d.Name
	switch {
	case watching:
		w, err := s.newWatcher(name, t.Trigger, reset)
		if err != nil {
			s.log.Error("フォルダを見張れません", "task", name, "error", err)
			return
		}
		ctx, cancel := context.WithCancel(s.ctx)
		done := make(chan struct{})
		s.wg.Go(func() {
			defer close(done)
			w.run(ctx)
		})
		s.triggers.stops[name] = func() { cancel(); <-done }
	case t.Trigger.Schedule != nil:
		args := t.Trigger.Args
		id := s.triggers.cron.Schedule(t.Trigger.Schedule, cron.FuncJob(func() {
			if s.triggers.paused.Load() {
				s.log.Info("一時停止中なので定期起動しません", "task", name)
				return
			}
			if _, err := s.startAutomatic(name, args); err != nil {
				s.log.Error("定期起動できません", "task", name, "error", err)
			}
		}))
		s.triggers.stops[name] = func() { s.triggers.cron.Remove(id) }
	}
}

// unschedule はタスクの自動の起動を止める。止まるまで待つ。
func (s *Service) unschedule(name string) {
	s.triggers.mu.Lock()
	defer s.triggers.mu.Unlock()
	s.stopTrigger(name)
}

// stopTrigger はタスクの自動の起動を止める。triggers.mu を持って呼ぶ。
func (s *Service) stopTrigger(name string) {
	if stop, ok := s.triggers.stops[name]; ok {
		delete(s.triggers.stops, name)
		stop()
	}
}

const pausedFlag = "scheduler.paused"

// SchedulerPaused は、すべてのタスクの自動の起動を一時停止しているかを返す。
func (s *Service) SchedulerPaused() bool { return s.triggers.paused.Load() }

// SetSchedulerPaused は、すべてのタスクの自動の起動を一時停止するか再開する。動いている実行と手で動かす実行は止めない。
// 一時停止の間に見張るフォルダに置かれたファイルでは、再開したときに起動する。
func (s *Service) SetSchedulerPaused(ctx context.Context, paused bool) error {
	if err := s.store.SetFlag(ctx, pausedFlag, paused); err != nil {
		return err
	}
	s.triggers.paused.Store(paused)
	s.events.notify()
	return nil
}

// startAutomatic は、日時で起動する承認済みのタスクを動かし始める。
func (s *Service) startAutomatic(name string, params map[string]any) (string, error) {
	d, err := s.store.Document(s.ctx, store.Tasks, name)
	if err != nil {
		return "", err
	}
	return s.startRun(s.ctx, d, params, automatic)
}

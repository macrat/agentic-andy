package gui

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

type exitLog struct {
	mu      sync.Mutex
	records []string
	pending int
	cleared int
}

func (l *exitLog) exit(release <-chan struct{}, result error) Exit {
	return Exit{
		Close: func() error {
			<-release
			return result
		},
		Record: func(err error) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.records = append(l.records, err.Error())
			return nil
		},
		Pending: func(error) func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.pending++
			return func() {
				l.mu.Lock()
				defer l.mu.Unlock()
				l.cleared++
			}
		},
	}
}

func (l *exitLog) state() ([]string, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.records...), l.pending, l.cleared
}

func released() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestCloserClosedWithoutError(t *testing.T) {
	var l exitLog
	c := newCloser(l.exit(released(), nil), slog.New(slog.DiscardHandler))
	if !c.end(time.Second) || c.failed() {
		t.Fatal("閉じ終わりません")
	}
	if r, p, cleared := l.state(); len(r) != 0 || p != cleared {
		t.Fatalf("%q %d %d", r, p, cleared)
	}
}

// ダイアログで見せたエラーは残さない。見せなかったエラーは 1 度だけ残す。
func TestCloserDeliversTheErrorOnce(t *testing.T) {
	var l exitLog
	c := newCloser(l.exit(released(), errors.New("disk full")), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	if err := c.result(); err == nil {
		t.Fatal("見せるエラーがありません")
	}
	c.ack()
	c.end(time.Second)
	if r, _, _ := l.state(); len(r) != 0 || !c.failed() {
		t.Fatalf("見せたエラーを残しました: %q", r)
	}

	// 見せている間に終わったら残す。
	var l2 exitLog
	c = newCloser(l2.exit(released(), errors.New("disk full")), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	if err := c.result(); err == nil {
		t.Fatal("見せるエラーがありません")
	}
	c.end(time.Second)
	c.end(time.Second)
	if err := c.result(); err != nil {
		t.Fatal("残したエラーをまた見せます")
	}
	if r, _, _ := l2.state(); len(r) != 1 {
		t.Fatalf("%q", r)
	}
}

// 閉じ終わらないうちに終わりかけたら仮の記録を残し、閉じ終えたら消して本当の結果を残す。
func TestCloserPendingUntilClosed(t *testing.T) {
	for _, result := range []error{nil, errors.New("disk full")} {
		var l exitLog
		release := make(chan struct{})
		c := newCloser(l.exit(release, result), slog.New(slog.DiscardHandler))
		if c.end(10 * time.Millisecond) {
			t.Fatal("閉じ終えたことになっています")
		}
		c.end(10 * time.Millisecond)
		if _, p, _ := l.state(); p != 1 {
			t.Fatalf("仮の記録 %d", p)
		}
		close(release)
		// 閉じ終えたのを見たときには、仮の記録を消して結果を残してある。
		if !c.wait(time.Second) {
			t.Fatal("閉じ終わりません")
		}
		r, _, cleared := l.state()
		if cleared != 1 || (result == nil) != (len(r) == 0) {
			t.Fatalf("%v: %q cleared=%d", result, r, cleared)
		}
	}
}

// 結果のエラーを Record で残せなければ、結果を仮の記録として残す。それも残せなければ、前の仮の記録を消さない。
func TestCloserKeepsPendingWhenRecordFails(t *testing.T) {
	for _, pendingWorks := range []bool{true, false} {
		var mu sync.Mutex
		kept := map[string]bool{}
		calls := 0
		release := make(chan struct{})
		c := newCloser(Exit{
			Close:  func() error { <-release; return errors.New("disk full") },
			Record: func(error) error { return errors.New("read-only") },
			Pending: func(err error) func() {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if calls > 1 && !pendingWorks {
					return nil
				}
				msg := err.Error()
				kept[msg] = true
				return func() {
					mu.Lock()
					defer mu.Unlock()
					delete(kept, msg)
				}
			},
		}, slog.New(slog.DiscardHandler))
		c.end(10 * time.Millisecond)
		close(release)
		if !c.wait(time.Second) {
			t.Fatal("閉じ終わりません")
		}
		mu.Lock()
		var real, generic bool
		for msg := range kept {
			if strings.Contains(msg, "disk full") {
				real = true
			} else {
				generic = true
			}
		}
		mu.Unlock()
		if pendingWorks && (!real || generic) || !pendingWorks && (real || !generic) {
			t.Fatalf("pendingWorks=%v: %v", pendingWorks, kept)
		}
	}
}

// 待たずに終わる前には、閉じ終えていなければ(閉じ始める前も)仮の記録を残す。閉じ終えていれば残さない。
func TestCloserInterrupt(t *testing.T) {
	var l exitLog
	release := make(chan struct{})
	c := newCloser(l.exit(release, nil), slog.New(slog.DiscardHandler))
	c.interrupt()
	if _, p, _ := l.state(); p != 1 {
		t.Fatal("閉じ始める前に仮の記録を残しません")
	}
	c.start()
	c.interrupt()
	c.interrupt()
	if _, p, _ := l.state(); p != 1 {
		t.Fatalf("仮の記録 %d", p)
	}
	close(release)
	c.wait(time.Second)
	c.end(time.Second)
	if r, p, cleared := l.state(); len(r) != 0 || p != 1 || cleared != 1 {
		t.Fatalf("%q %d %d", r, p, cleared)
	}

	var l2 exitLog
	c = newCloser(l2.exit(released(), nil), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	c.interrupt()
	if _, p, _ := l2.state(); p != 0 {
		t.Fatal("閉じ終えたのに仮の記録を残しました")
	}
	// ダイアログで見せている途中(まだ見ていない)なら、閉じた結果のエラーを残す。
	var l3 exitLog
	c = newCloser(l3.exit(released(), errors.New("disk full")), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	if c.result() == nil {
		t.Fatal("見せるエラーがありません")
	}
	c.interrupt()
	if r, _, _ := l3.state(); len(r) != 1 {
		t.Fatalf("見ていないエラーを残しません: %q", r)
	}
}

// 閉じ終わらなければ、何度待っても、閉じ始めてから合わせて closeTimeout までしか待たない。
func TestCloserWaitsAtMostCloseTimeoutInTotal(t *testing.T) {
	old := closeTimeout
	closeTimeout = 100 * time.Millisecond
	defer func() { closeTimeout = old }()
	var l exitLog
	release := make(chan struct{})
	defer close(release)
	c := newCloser(l.exit(release, nil), slog.New(slog.DiscardHandler))
	begin := time.Now()
	if c.wait(time.Hour) || c.end(time.Hour) || c.end(time.Hour) {
		t.Fatal("閉じ終えたことになっています")
	}
	if d := time.Since(begin); d > time.Second {
		t.Fatalf("%v 待ちました", d)
	}
}

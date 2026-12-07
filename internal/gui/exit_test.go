package gui

import (
	"errors"
	"log/slog"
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
		Record: func(err error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.records = append(l.records, err.Error())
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
	if !c.wait(time.Second) {
		t.Fatal("閉じ終わりません")
	}
	c.settle()
	if r, p, _ := l.state(); len(r) != 0 || p != 0 {
		t.Fatalf("%q %d", r, p)
	}
}

// ダイアログで見せたエラーは残さない。見せなかったエラーは 1 度だけ残す。
func TestCloserDeliversTheErrorOnce(t *testing.T) {
	var l exitLog
	c := newCloser(l.exit(released(), errors.New("disk full")), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	if err := c.claim(); err == nil {
		t.Fatal("見せるエラーがありません")
	}
	c.settle()
	if r, _, _ := l.state(); len(r) != 0 {
		t.Fatalf("見せたエラーを残しました: %q", r)
	}

	var l2 exitLog
	c = newCloser(l2.exit(released(), errors.New("disk full")), slog.New(slog.DiscardHandler))
	c.wait(time.Second)
	c.settle()
	c.settle()
	if err := c.claim(); err != nil {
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
		if c.wait(10 * time.Millisecond) {
			t.Fatal("閉じ終えたことになっています")
		}
		c.settle()
		c.settle()
		if _, p, _ := l.state(); p != 1 {
			t.Fatalf("仮の記録 %d", p)
		}
		close(release)
		c.wait(time.Second)
		for deadline := time.Now().Add(time.Second); ; time.Sleep(time.Millisecond) {
			r, _, cleared := l.state()
			if cleared == 1 && (result == nil || len(r) == 1) {
				if result == nil && len(r) != 0 {
					t.Fatalf("閉じられたのにエラーを残しました: %q", r)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%v: %q cleared=%d", result, r, cleared)
			}
		}
	}
}

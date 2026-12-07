package gui

import (
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"
)

// Exit は、終わるときにデータフォルダを閉じるためのもの。
type Exit struct {
	Close  func() error      // データフォルダを閉じる(1 度だけ呼ぶ)
	Record func(error) error // 次の起動で知らせるよう、エラーを残す
	// Pending は、閉じ終わらないうちにプロセスが終わるかもしれないことを残す。返す関数で、残したものを消す。
	Pending func(error) (clear func())
}

// closer は、データフォルダを 1 度だけ閉じ、その結果のエラーを 1 度だけ届ける。届け方は 2 つ。
// 利用者がその場で見られる(「終了」で閉じた)なら、result で受け取ってダイアログで見せ、見たら ack を呼ぶ。
// 終わりかけで見せられないなら end が残す。閉じ終わらないうちに終わりかけたら仮の記録を残し、閉じ終えたら
// 結果を残してから仮の記録を消す(結果を残せなければ、仮の記録を残したままにする)。
type closer struct {
	exit Exit
	lg   *slog.Logger

	once sync.Once
	done chan struct{}
	err  error

	mu      sync.Mutex
	ending  bool   // 終わりかけ(結果を見せられない)
	handled bool   // 結果のエラーを届けたか(残したか、利用者がダイアログで見たか)
	clear   func() // 仮の記録を消す
}

func newCloser(exit Exit, lg *slog.Logger) *closer {
	return &closer{exit: exit, lg: lg, done: make(chan struct{})}
}

// start は閉じ始める(2 度目からは何もしない)。
func (c *closer) start() {
	c.once.Do(func() {
		go func() {
			err := c.exit.Close()
			// 結果を届けて仮の記録を消してから、閉じ終えたことにする(閉じ終えたのを見てプロセスを終えても失わないよう)。
			// 途中で止められても失わないよう、結果を残してから仮の記録を消す。
			c.mu.Lock()
			defer c.mu.Unlock()
			c.err = err
			kept := true
			if c.ending {
				kept = c.deliver()
			}
			if c.clear != nil && kept {
				c.clear()
				c.clear = nil
			}
			close(c.done)
		}()
	})
}

// wait は閉じ終えるのを d まで待ち、閉じ終えたかを返す。
func (c *closer) wait(d time.Duration) bool {
	c.start()
	select {
	case <-c.done:
		return true
	case <-time.After(d):
		return false
	}
}

// result は、閉じ終えた結果のうち、まだ届けていないエラー(閉じ終えるまで待つ)。利用者にダイアログで見せたら ack を呼ぶ。
func (c *closer) result() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handled {
		return nil
	}
	return c.err
}

// ack は、結果のエラーを利用者が見たことにする(残さない)。
func (c *closer) ack() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handled = true
}

// failed は、閉じ終えて、閉じられなかったか。
func (c *closer) failed() bool {
	select {
	case <-c.done:
		return c.err != nil
	default:
		return false
	}
}

// end は、終わりかけたときに呼び、閉じ終えるのを d まで待って、閉じ終えたかを返す。結果のエラーは残し、
// 閉じ終わらないうちは仮の記録を残す(待っている間に止められても失わないよう、待つ前に残す。閉じ終えたら消す)。
func (c *closer) end(d time.Duration) bool {
	c.start()
	c.mu.Lock()
	c.ending = true
	select {
	case <-c.done:
		c.deliver()
	default:
		if c.clear == nil {
			c.clear = c.exit.Pending(fmt.Errorf("データフォルダを閉じ終わらないうちに終了を求められました"))
		}
	}
	c.mu.Unlock()
	return c.wait(d)
}

// deliver は結果のエラーを残し(mu を持って呼ぶ)、届けたか(届けるものがなかったか)を返す。
func (c *closer) deliver() bool {
	if c.handled || c.err == nil {
		return true
	}
	c.lg.Error("データフォルダを正しく閉じられません", "err", c.err)
	if err := c.exit.Record(fmt.Errorf("データフォルダを正しく閉じられません: %w", c.err)); err != nil {
		c.lg.Error("終了のときのエラーを残せません", "err", err)
		return false
	}
	c.handled = true
	return true
}

// quitTimeout は、OS から終了を求められたときに、応える前にデータフォルダを閉じ終えるのを待つ長さ。
// OS がサインアウトなどで待つ長さより短くする(Windows はおよそ 5 秒で止める)。
var quitTimeout = func() time.Duration {
	if runtime.GOOS == "windows" {
		return 4 * time.Second
	}
	return 10 * time.Second
}()

// closeTimeout は、「終了」や画面が終わったあとに、データフォルダを閉じ終えるのを待つ長さ
// (閉じ終わらないまま、ロックを持って残り続けないように)。
const closeTimeout = 30 * time.Second

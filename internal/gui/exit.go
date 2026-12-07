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
	Close  func() error // データフォルダを閉じる(1 度だけ呼ぶ)
	Record func(error)  // 次の起動で知らせるよう、エラーを残す
	// Pending は、閉じ終わらないうちにプロセスが終わるかもしれないことを残す。返す関数で、残したものを消す。
	Pending func(error) (clear func())
}

// closer は、データフォルダを 1 度だけ閉じ、その結果のエラーを 1 度だけ届ける。届け方は 2 つ。
// 利用者がその場で見られる(「終了」で閉じた)ならダイアログで見せる(claim)。終わりかけで見せられないなら残す(settle)。
// 閉じ終わらないうちに終わりかけたら仮の記録を残し、閉じ終えたら消して本当の結果を届ける。
type closer struct {
	exit Exit
	lg   *slog.Logger

	once sync.Once
	done chan struct{}
	err  error

	mu      sync.Mutex
	ending  bool   // 終わりかけ(結果を見せられない)
	handled bool   // 結果のエラーを届けたか、届ける役を引き受けたか
	clear   func() // 仮の記録を消す
}

func newCloser(exit Exit, lg *slog.Logger) *closer {
	return &closer{exit: exit, lg: lg, done: make(chan struct{})}
}

// start は閉じ始める(2 度目からは何もしない)。
func (c *closer) start() {
	c.once.Do(func() {
		go func() {
			c.err = c.exit.Close()
			close(c.done)
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.clear != nil {
				c.clear()
				c.clear = nil
			}
			if c.ending {
				c.deliver()
			}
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

// claim は、閉じ終えた結果のエラーを利用者に見せる役を引き受ける。引き受けたら(まだ誰も届けていなければ)エラーを返す。
func (c *closer) claim() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.handled || c.err == nil {
		return nil
	}
	c.handled = true
	return c.err
}

// settle は、終わりかけたときに呼ぶ。閉じ終えていれば結果のエラーを残し、閉じ終わっていなければ仮の記録を残す
// (閉じ終えたら、仮の記録を消して結果のエラーを残す)。
func (c *closer) settle() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ending = true
	select {
	case <-c.done:
		c.deliver()
	default:
		if c.clear == nil && !c.handled {
			c.clear = c.exit.Pending(fmt.Errorf("データフォルダを閉じ終わらないうちに終了を求められました"))
		}
	}
}

// deliver は結果のエラーを残す(mu を持って呼ぶ)。
func (c *closer) deliver() {
	if c.handled || c.err == nil {
		return
	}
	c.handled = true
	c.lg.Error("データフォルダを正しく閉じられません", "err", c.err)
	c.exit.Record(fmt.Errorf("データフォルダを正しく閉じられません: %w", c.err))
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

package gui

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// alerter は、チャットに出せなかった知らせ(app.App.Alerts)を OS の通知で出す。
// 通知を使えない(macOS で .app に入っていない、Linux で通知のデーモンがないなど)か、出せなかったときは、
// ウィンドウを前に出して、画面の上端の知らせを見せる。
type alerter struct {
	ns *notifications.NotificationService
	// show はウィンドウを前に出す。アプリを終え始めて出せなければ false。
	show     func() bool
	relaunch []string // OS の通知を押してアプリを起動し直すときに付ける引数
	// record は、アプリを終えたあとの知らせ(データフォルダを閉じている間のものなど)を、次の起動で知らせるよう残す。
	record func(error) error
	// ending は、アプリを終え始めたか(データフォルダを閉じ始めると、ウィンドウを出さない)。
	ending func() bool
	lg     *slog.Logger

	mu       sync.Mutex
	started  bool            // アプリが起動したか(起動する前の知らせは、起動したときに ready で出す)
	shown    map[string]bool // 出した知らせ(利用者が閉じるまで、同じ知らせを二度出さない)
	prepared bool            // OS の通知を準備できたか
	usable   bool            // OS の通知が許可されて使えるか
	closed   bool            // アプリを終えて、OS の通知もウィンドウも使えない
	sending  sync.WaitGroup  // mark して、まだ出し終えていない知らせ
}

// ServiceStartup は OS の通知を準備する。使えなくてもアプリは起動する。許可を求めるのは ready でする
// (macOS では利用者が答えるまで戻らず、ここで待つとウィンドウもトレイも出ないため)。
func (n *alerter) ServiceStartup(ctx context.Context, opts application.ServiceOptions) error {
	err := n.ns.ServiceStartup(ctx, opts)
	if err != nil {
		n.lg.Warn("OS の通知を使えません", "err", err)
	} else if err := relaunchWith(application.Get().Config().Name, n.relaunch); err != nil {
		n.lg.Warn("OS の通知を押したときに開くデータフォルダを設定できません", "err", err)
	}
	// 通知を押したら、知らせの全文を見られるようウィンドウを出す。
	n.ns.OnNotificationResponse(func(r notifications.NotificationResult) {
		if r.Error == nil && r.Response.ActionIdentifier == notifications.DefaultActionIdentifier {
			n.show()
		}
	})
	n.mu.Lock()
	n.prepared = err == nil
	n.mu.Unlock()
	return nil
}

// authorize は OS の通知の許可を求め、許可されれば使う。
func (n *alerter) authorize() {
	n.mu.Lock()
	prepared := n.prepared
	n.mu.Unlock()
	if !prepared {
		return
	}
	ok, err := n.ns.RequestNotificationAuthorization()
	if !ok {
		n.lg.Warn("OS の通知が許可されていません", "err", err)
		return
	}
	n.mu.Lock()
	n.usable = !n.closed // 許可を求めている間に終えたなら使わない
	n.mu.Unlock()
}

// ServiceShutdown は OS の通知を止める(出している途中の知らせを待ってから)。このあとの知らせ(データフォルダを
// 閉じている間のものなど)は、出さずに record で残す。
func (n *alerter) ServiceShutdown() error {
	n.mu.Lock()
	prepared := n.prepared
	n.closed, n.prepared, n.usable = true, false, false
	n.mu.Unlock()
	n.sending.Wait()
	if !prepared {
		return nil
	}
	return n.ns.ServiceShutdown()
}

// mark は知らせを出すことにして、OS の通知かウィンドウで出すべきか(notify)と、アプリを終え始めたので
// 残すべきか(keep)を返す。アプリが起動する前(起動したときに ready で出す)と、出して利用者がまだ閉じていない
// 知らせなら、どちらも false。notify なら、出し終えるまで(send が戻るまで)ServiceShutdown を待たせる。
func (n *alerter) mark(text string) (notify, keep bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.started || n.shown[text] {
		return false, false
	}
	if n.shown == nil {
		n.shown = map[string]bool{}
	}
	n.shown[text] = true
	if n.closing() {
		return false, true
	}
	n.sending.Add(1) // closed にしたあとは Add しないので、ServiceShutdown の Wait と重ならない
	return true, false
}

// closing は、アプリを終え始めたか。mu を持って呼ぶ。
func (n *alerter) closing() bool {
	return n.closed || n.ending != nil && n.ending()
}

// keep は、アプリを終えたあとの知らせを、次の起動で知らせるよう残す。終えるまでに残し終えるよう、知らせを
// 受け取ったその場で呼ぶ(データフォルダのロックを外す前に書き終える)。
func (n *alerter) keep(text string) {
	if n.record == nil {
		return
	}
	if err := n.record(errors.New(text)); err != nil {
		n.lg.Error("アプリを終えたあとの知らせを、次の起動で知らせるように残せません", "text", text, "err", err)
	}
}

// send は mark した知らせを OS の通知で出す。通知を使えなければウィンドウを前に出す。出すまでにアプリを
// 終え始めたら、出さずに残す。
func (n *alerter) send(text string) {
	done := n.deliver(text)
	n.sending.Done() // ウィンドウを出すのは待たせない(終える途中のメインスレッドを待ち合わせないため)
	if !done && !n.show() {
		n.keep(text) // ウィンドウを出そうとする間に終え始めた
	}
}

// deliver は、知らせを OS の通知で出すか、アプリを終え始めたので残す。どちらもできなければ false。
func (n *alerter) deliver(text string) bool {
	n.mu.Lock()
	closing, usable := n.closing(), n.usable
	n.mu.Unlock()
	if !closing && usable {
		err := n.ns.SendNotification(notifications.NotificationOptions{ID: rand.Text(), Title: "Agentic Andy", Body: text})
		if err == nil {
			return true
		}
		n.lg.Warn("OS の通知を出せません", "err", err)
		n.mu.Lock()
		closing = n.closing()
		n.mu.Unlock()
	}
	if closing {
		n.keep(text)
	}
	return closing
}

// alert は知らせを 1 つ出す(mark と send)。
func (n *alerter) alert(text string) {
	switch notify, keep := n.mark(text); {
	case keep:
		n.keep(text)
	case notify:
		n.send(text)
	}
}

// published は app.TopicAlerts を受け取ったときに呼ぶ。増えた知らせ(data が文字列)は出し、
// 利用者が閉じたとき(data が nil)は、閉じたあとに同じトラブルが起きたらまた出すようにする。
// 知らせを出すかはその場で決め(閉じたことと順番が入れ替わらないように)、出すのは別の goroutine でする
// (OS の通知を出し終えるのを、知らせた側に待たせない)。
func (n *alerter) published(data any) {
	text, ok := data.(string)
	if !ok {
		n.mu.Lock()
		n.shown = nil
		n.mu.Unlock()
		return
	}
	switch notify, keep := n.mark(text); {
	case keep:
		n.keep(text)
	case notify:
		go n.send(text)
	}
}

// ready は、アプリが起動したときに呼び、OS の通知の許可を求めてから、それまでに残っている知らせ(alerts が返すもの)を出す。
// 許可を求めている間(macOS では利用者が答えるまで)に増えた知らせは、ウィンドウを前に出して見せる。
func (n *alerter) ready(alerts func() []string) {
	n.mu.Lock()
	n.started = true
	n.mu.Unlock()
	n.authorize()
	for _, t := range alerts() {
		n.alert(t)
	}
}

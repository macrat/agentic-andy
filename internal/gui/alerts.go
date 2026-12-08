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
	ns       *notifications.NotificationService
	show     func()
	relaunch []string // OS の通知を押してアプリを起動し直すときに付ける引数
	// record は、アプリを終えたあとの知らせ(データフォルダを閉じている間のものなど)を、次の起動で知らせるよう残す。
	record func(error) error
	lg     *slog.Logger

	mu       sync.Mutex
	started  bool            // アプリが起動したか(起動する前の知らせは、起動したときに ready で出す)
	shown    map[string]bool // 出した知らせ(利用者が閉じるまで、同じ知らせを二度出さない)
	prepared bool            // OS の通知を準備できたか
	usable   bool            // OS の通知が許可されて使えるか
	closed   bool            // アプリを終えて、OS の通知もウィンドウも使えない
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
	n.usable = true
	n.mu.Unlock()
}

// ServiceShutdown は OS の通知を止める。このあとの知らせ(データフォルダを閉じている間のものなど)は、
// 出さずに record で残す。
func (n *alerter) ServiceShutdown() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	prepared := n.prepared
	n.closed, n.prepared, n.usable = true, false, false
	if !prepared {
		return nil
	}
	return n.ns.ServiceShutdown()
}

// mark は知らせを出すことにして、出すべきかを返す。アプリが起動する前(起動したときに ready で出す)と、
// 出して利用者がまだ閉じていない知らせなら false。
func (n *alerter) mark(text string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.started || n.shown[text] {
		return false
	}
	if n.shown == nil {
		n.shown = map[string]bool{}
	}
	n.shown[text] = true
	return true
}

// send は mark した知らせを OS の通知で出す。通知を使えなければウィンドウを前に出す。
func (n *alerter) send(text string) {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		if n.record == nil {
			return
		}
		if err := n.record(errors.New(text)); err != nil {
			n.lg.Error("アプリを終えたあとの知らせを、次の起動で知らせるように残せません", "text", text, "err", err)
		}
		return
	}
	if n.usable { // 通知を止める(ServiceShutdown)のと重ならないよう、mu を持ったまま出す
		err := n.ns.SendNotification(notifications.NotificationOptions{ID: rand.Text(), Title: "Agentic Andy", Body: text})
		n.mu.Unlock()
		if err == nil {
			return
		}
		n.lg.Warn("OS の通知を出せません", "err", err)
	} else {
		n.mu.Unlock()
	}
	n.show()
}

// alert は知らせを 1 つ出す(mark と send)。
func (n *alerter) alert(text string) {
	if n.mark(text) {
		n.send(text)
	}
}

// published は app.TopicAlerts を受け取ったときに呼ぶ。増えた知らせ(data が文字列)は出し、
// 利用者が閉じたとき(data が nil)は、閉じたあとに同じトラブルが起きたらまた出すようにする。
// 知らせを出すかはその場で決め(閉じたことと順番が入れ替わらないように)、出すのは別の goroutine でする。
func (n *alerter) published(data any) {
	text, ok := data.(string)
	if !ok {
		n.mu.Lock()
		n.shown = nil
		n.mu.Unlock()
		return
	}
	if n.mark(text) {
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

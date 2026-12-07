package gui

import (
	"context"
	"crypto/rand"
	"log/slog"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// alerter は、チャットに出せなかった知らせ(app.App.Alerts)を OS の通知で出す。
// 通知を使えない(macOS で .app に入っていない、Linux で通知のデーモンがないなど)か、出せなかったときは、
// ウィンドウを前に出して、画面の上端の知らせを見せる。
type alerter struct {
	ns   *notifications.NotificationService
	show func()
	lg   *slog.Logger

	mu      sync.Mutex
	started bool            // アプリが起動したか(起動する前の知らせは、起動したときに ready でまとめて出す)
	shown   map[string]bool // 出した知らせ(利用者が閉じるまで、同じ知らせを二度出さない)
	usable  bool            // OS の通知を使えるか
}

// ServiceStartup は OS の通知を使えるようにする。使えなくてもアプリは起動する。
func (n *alerter) ServiceStartup(ctx context.Context, opts application.ServiceOptions) error {
	usable := false
	if err := n.ns.ServiceStartup(ctx, opts); err != nil {
		n.lg.Warn("OS の通知を使えません", "err", err)
	} else if ok, err := n.ns.RequestNotificationAuthorization(); !ok {
		n.lg.Warn("OS の通知が許可されていません", "err", err)
		if err := n.ns.ServiceShutdown(); err != nil {
			n.lg.Warn("OS の通知を片付けられません", "err", err)
		}
	} else {
		usable = true
	}
	n.mu.Lock()
	n.usable = usable
	n.mu.Unlock()
	return nil
}

func (n *alerter) ServiceShutdown() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.usable {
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
	usable := n.usable
	n.mu.Unlock()
	if usable {
		err := n.ns.SendNotification(notifications.NotificationOptions{ID: rand.Text(), Title: "Agentic Andy", Body: text})
		if err == nil {
			return
		}
		n.lg.Warn("OS の通知を出せません", "err", err)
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

// ready は、アプリが起動したときに呼び、起動する前から残っている知らせ(alerts が返すもの)を出す。
func (n *alerter) ready(alerts func() []string) {
	n.mu.Lock()
	n.started = true
	n.mu.Unlock()
	for _, t := range alerts() {
		n.alert(t)
	}
}

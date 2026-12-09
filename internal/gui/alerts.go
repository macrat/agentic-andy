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
// ウィンドウを前に出して、画面の上端の知らせを見せる。アプリを終え始めたあとは出さない
// (利用者が閉じていない知らせは、データフォルダを閉じるときに次の起動で知らせるよう残す)。
type alerter struct {
	ns       *notifications.NotificationService
	show     func()   // ウィンドウを前に出す(アプリを終え始めたら出さない)
	relaunch []string // OS の通知を押してアプリを起動し直すときに付ける引数
	lg       *slog.Logger

	mu       sync.Mutex
	started  bool            // アプリが起動したか(起動する前の知らせは、起動したときに ready で出す)
	shown    map[string]bool // 出した知らせ(利用者が閉じるまで、同じ知らせを二度出さない)
	prepared bool            // OS の通知を準備できたか
	usable   bool            // OS の通知が許可されて使えるか
	closed   bool            // アプリを終えて、OS の通知が使えない
	sending  sync.WaitGroup  // 出している途中の OS の通知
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

// ServiceShutdown は OS の通知を止める(出している途中の通知を待ってから)。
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

// mark は知らせを出すことにする。アプリが起動する前(起動したときに ready で出す)か終えたあと、
// 出して利用者がまだ閉じていない知らせなら false。
func (n *alerter) mark(text string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.started || n.closed || n.shown[text] {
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
	if usable {
		n.sending.Add(1) // closed にしたあとは usable でないので、ServiceShutdown の Wait と重ならない
	}
	n.mu.Unlock()
	if usable {
		err := n.ns.SendNotification(notifications.NotificationOptions{ID: rand.Text(), Title: "Agentic Andy", Body: text})
		n.sending.Done()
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

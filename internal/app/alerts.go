package app

import "slices"

// TopicAlerts は、andy.db に書けないなどで、チャットに出せない知らせが増えたことを伝える(data は増えた知らせ)。
const TopicAlerts = "alerts"

// alert は、andy.db を通さずに利用者に知らせる。andy.db に書けない・読めないときのように、
// チャットに出せないトラブルに使う。利用者が閉じるまで、同じ知らせは重ねない。
// Alert は、andy.db の外で見つかったトラブル(前の終了のときのエラーなど)を知らせる。
func (a *App) Alert(msg string, err error) { a.alert(msg, err) }

func (a *App) alert(msg string, err error) {
	a.log.Error(msg, "err", err)
	text := msg + ": " + err.Error()
	a.mu.Lock()
	dup := slices.Contains(a.alerts, text)
	if !dup {
		a.alerts = append(a.alerts, text)
	}
	a.mu.Unlock()
	if !dup {
		a.bus.Publish(TopicAlerts, text)
	}
}

// Alerts は、利用者がまだ閉じていない、チャットに出せなかった知らせ。
func (a *App) Alerts() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.alerts)
}

// DismissAlerts は、チャットに出せなかった知らせを閉じる。
func (a *App) DismissAlerts() {
	a.mu.Lock()
	a.alerts = nil
	a.mu.Unlock()
	a.bus.Publish(TopicAlerts, nil)
}

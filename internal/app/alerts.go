package app

import "slices"

// Alert は、andy.db を通さずに利用者に知らせる。andy.db に書けない・読めないときのようにチャットに出せないトラブルと、
// andy.db の外で見つかったトラブル(前の終了のときのエラーなど)に使う。利用者が閉じるまで、同じ知らせは重ねない。
func (a *App) Alert(msg string, err error) {
	text := msg + ": " + err.Error()
	a.mu.Lock()
	dup := slices.Contains(a.alerts, text)
	if !dup {
		a.alerts = append(a.alerts, text)
	}
	a.mu.Unlock()
	if dup {
		return
	}
	a.log.Error(msg, "err", err)
	a.bus.Publish(TopicAlerts, text)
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

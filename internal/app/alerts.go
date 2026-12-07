package app

import "slices"

// Alert は、andy.db を通さずに利用者に知らせる。andy.db に書けない・読めないときのようにチャットに出せないトラブルと、
// andy.db の外で見つかったトラブル(前の終了のときのエラーなど)に使う。利用者が閉じるまで、同じ知らせは重ねない。
func (a *App) Alert(msg string, err error) {
	text := msg + ": " + err.Error()
	a.alertMu.Lock()
	defer a.alertMu.Unlock()
	if slices.Contains(a.alerts, text) {
		return
	}
	a.alerts = append(a.alerts, text)
	a.log.Error(msg, "err", err)
	a.bus.Publish(TopicAlerts, text)
}

// Alerts は、利用者がまだ閉じていない、チャットに出せなかった知らせ。
func (a *App) Alerts() []string {
	a.alertMu.Lock()
	defer a.alertMu.Unlock()
	return slices.Clone(a.alerts)
}

// DismissAlerts は、チャットに出せなかった知らせのうち、利用者が見た texts を閉じる(見る前に増えたものは残す)。
func (a *App) DismissAlerts(texts []string) {
	a.alertMu.Lock()
	defer a.alertMu.Unlock()
	a.alerts = slices.DeleteFunc(a.alerts, func(t string) bool { return slices.Contains(texts, t) })
	a.bus.Publish(TopicAlerts, nil)
}

package gui

import (
	"log/slog"
	"testing"
)

// OS の通知を使えないときは、ウィンドウを前に出して画面の知らせを見せる。アプリが起動する前の知らせは、起動したときに出す。
func TestAlerterWithoutOSNotifications(t *testing.T) {
	shown := 0
	n := &alerter{show: func() bool { shown++; return true }, lg: slog.New(slog.DiscardHandler)}
	n.alert("起動する前の知らせ")
	if shown != 0 {
		t.Fatal("アプリが起動する前にウィンドウを出そうとした")
	}
	n.ready(func() []string { return []string{"起動する前の知らせ"} })
	if shown != 1 {
		t.Fatalf("起動したときに残っている知らせを出していない: shown=%d", shown)
	}
	n.alert("起動したあとの知らせ")
	if shown != 2 {
		t.Fatalf("起動したあとの知らせでウィンドウを出していない: shown=%d", shown)
	}
	n.alert("起動したあとの知らせ")
	if shown != 2 {
		t.Fatal("同じ知らせを二度出した")
	}
	n.published(nil)
	n.alert("起動したあとの知らせ")
	if shown != 3 {
		t.Fatal("利用者が閉じたあとに同じトラブルが起きても出さない")
	}
}

// アプリを終えたあとの知らせは、出さずに次の起動で知らせるよう残す。
func TestAlerterAfterShutdown(t *testing.T) {
	shown := 0
	var recorded []string
	n := &alerter{show: func() bool { shown++; return true }, record: func(err error) error { recorded = append(recorded, err.Error()); return nil },
		lg: slog.New(slog.DiscardHandler)}
	n.ready(func() []string { return nil })
	if err := n.ServiceShutdown(); err != nil {
		t.Fatal(err)
	}
	n.alert("閉じている間の知らせ")
	if shown != 0 || len(recorded) != 1 || recorded[0] != "閉じている間の知らせ" {
		t.Fatalf("shown=%d recorded=%v", shown, recorded)
	}
}

// データフォルダを閉じ始めたあと(ウィンドウを出さなくなったあと)の知らせも、出さずに残す。
func TestAlerterWhileClosing(t *testing.T) {
	shown, ending := 0, false
	var recorded []string
	n := &alerter{show: func() bool { shown++; return true }, record: func(err error) error { recorded = append(recorded, err.Error()); return nil },
		ending: func() bool { return ending }, lg: slog.New(slog.DiscardHandler)}
	n.ready(func() []string { return nil })
	notify, _ := n.mark("閉じ始める前に受け取った知らせ")
	ending = true
	n.published("閉じ始めたあとの知らせ")
	if notify {
		n.send("閉じ始める前に受け取った知らせ")
	}
	n.sending.Wait()
	if shown != 0 || len(recorded) != 2 {
		t.Fatalf("shown=%d recorded=%v", shown, recorded)
	}
}

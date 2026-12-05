package gui

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebitengine/purego"
	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

// 画面のアプリはプロセスに 1 つで、GTK はメインのスレッドで動かす。
// そこでテストは自分自身を別のプロセスとして起動し、そのメインのスレッドでアプリを動かす。
const helperEnv = "ANDY_GUI_TEST_URL"

func TestMain(m *testing.M) {
	if url := os.Getenv(helperEnv); url != "" {
		os.Exit(helper(url))
	}
	os.Exit(m.Run())
}

// helper はアプリを動かし、標準入力の命令に答える。答えは reply の印を付けて標準出力に出す。
func helper(url string) int {
	a, err := New(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s := &fakeScheduler{notify: make(chan struct{}, 1)}
	a.app.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		go func() {
			in := bufio.NewScanner(os.Stdin)
			for in.Scan() {
				answer := "ok"
				switch in.Text() {
				case "resume":
					s.set(false)
				case "close":
					a.window.Close()
				case "visible":
					answer = fmt.Sprint(a.window.IsVisible())
				case "hide":
					application.InvokeSync(func() { a.window.Hide() })
				case "notify":
					// 通知を使えるようになるのを待ってから出す
					for a.notifier.Load() == nil {
						time.Sleep(10 * time.Millisecond)
					}
					// 出し終えてから答える。通知を押したことは、出し終えた通知にしか届かない
					a.notify(Notice{ID: "task-x", Title: "タスク x が承認を待っています", Body: "確かめてください", Path: "/tasks/x"})
				}
				fmt.Println(reply + answer)
			}
		}()
	})
	if err := a.Run(url, s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

const reply = "andy-test: "

// fakeScheduler は、トレイから切り替えられると標準出力に知らせ、set で画面から切り替えたふりをする。
type fakeScheduler struct {
	mu     sync.Mutex
	paused bool
	notify chan struct{}
}

func (s *fakeScheduler) SchedulerPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

func (s *fakeScheduler) SetSchedulerPaused(_ context.Context, paused bool) error {
	s.set(paused)
	fmt.Printf("%spaused=%v\n", reply, paused)
	return nil
}

func (s *fakeScheduler) set(paused bool) {
	s.mu.Lock()
	s.paused = paused
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *fakeScheduler) Subscribe() (<-chan struct{}, func()) { return s.notify, func() {} }

func TestLinuxTrayAndWindow(t *testing.T) {
	env, conn := desktopSession(t)
	w := startWatcher(t, conn)

	loaded := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(rw http.ResponseWriter, _ *http.Request) {
		io.WriteString(rw, `<!doctype html><script>fetch("/loaded")</script>`)
	})
	mux.HandleFunc("/loaded", func(http.ResponseWriter, *http.Request) {
		select {
		case loaded <- struct{}{}:
		default:
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	app := startHelper(t, env, srv.URL+"/")

	// トレイが登録され、窓が画面を開いてスクリプトまで動く
	var item dbus.BusObject
	select {
	case sender := <-w.items:
		item = conn.Object(sender, "/StatusNotifierItem")
	case <-app.exited:
		t.Fatal("トレイを出す前に終わりました")
	case <-time.After(30 * time.Second):
		t.Fatal("トレイが登録されません")
	}
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatal("窓が画面を開きません")
	}

	property := func(name string) any {
		t.Helper()
		v, err := item.GetProperty("org.kde.StatusNotifierItem." + name)
		if err != nil {
			t.Fatal(err)
		}
		return v.Value()
	}
	if tooltip := property("ToolTip"); !strings.Contains(fmt.Sprint(tooltip), "Agentic Andy") {
		t.Errorf("ToolTip = %v", tooltip)
	}
	if fmt.Sprint(property("IconPixmap")) == "[]" {
		t.Error("アイコンがありません")
	}
	menu := trayMenu{conn.Object(item.Destination(), property("Menu").(dbus.ObjectPath))}
	if got, want := menu.labels(t), []string{"開く", "すべて一時停止", "終了"}; !slices.Equal(got, want) {
		t.Fatalf("メニュー = %v, want %v", got, want)
	}

	// トレイの一時停止を押すと切り替わり、画面からの切り替えもトレイに映る
	menu.click(t, "すべて一時停止")
	app.expect(t, "paused=true")
	menu.waitToggle(t, "すべて一時停止", 1)
	app.send(t, "resume", "ok")
	menu.waitToggle(t, "すべて一時停止", 0)

	// 窓を閉じても動き続け、トレイのアイコンを押すと出てくる
	app.send(t, "close", "ok")
	app.waitVisible(t, false)
	if call := item.Call("org.kde.StatusNotifierItem.Activate", 0, int32(0), int32(0)); call.Err != nil {
		t.Fatal(call.Err)
	}
	app.waitVisible(t, true)

	// トレイを映す側がいなければ、隠さずに残す
	w.props.SetMust("org.kde.StatusNotifierWatcher", "IsStatusNotifierHostRegistered", false)
	app.send(t, "close", "ok")
	time.Sleep(time.Second) // 閉じる知らせは遅れて届くので、届いたあとで確かめる
	app.send(t, "visible", "true")

	// 2 つ目の起動はすぐに終わる
	second := startHelper(t, env, srv.URL+"/")
	select {
	case err := <-second.exited:
		if err != nil {
			t.Fatalf("2 つ目の起動: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("2 つ目の起動が終わりません")
	}
	select {
	case err := <-app.exited:
		t.Fatalf("2 つ目の起動で 1 つ目が終わりました: %v", err)
	default:
	}

	// トレイの終了で止まる
	menu.click(t, "終了")
	select {
	case err := <-app.exited:
		if err != nil {
			t.Fatalf("終了: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("終了しません")
	}
}

// 窓が隠れているときの知らせは OS の通知になり、押すと窓が出てその画面を開く。
func TestLinuxNotification(t *testing.T) {
	env, conn := desktopSession(t)
	n := startNotifications(t, conn)

	hashes := make(chan string, 4)
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", func(rw http.ResponseWriter, _ *http.Request) {
		io.WriteString(rw, `<!doctype html><script>
			fetch("/hash?h=")
			addEventListener("hashchange", () => fetch("/hash?h=" + encodeURIComponent(location.hash)))
		</script>`)
	})
	mux.HandleFunc("/hash", func(_ http.ResponseWriter, r *http.Request) { hashes <- r.URL.Query().Get("h") })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	app := startHelper(t, env, srv.URL+"/")
	select {
	case <-hashes:
	case <-time.After(30 * time.Second):
		t.Fatal("窓が画面を開きません")
	}

	app.send(t, "hide", "ok")
	app.waitVisible(t, false)
	app.send(t, "notify", "ok")
	var sent notification
	select {
	case sent = <-n.sent:
	case <-time.After(10 * time.Second):
		t.Fatal("通知が来ません")
	}
	if sent.summary != "タスク x が承認を待っています" || sent.body != "確かめてください" || !slices.Contains(sent.actions, "default") {
		t.Errorf("通知 = %+v", sent)
	}
	if err := conn.Emit(notificationsPath, notificationsIface+".ActionInvoked", sent.id, "default"); err != nil {
		t.Fatal(err)
	}
	app.waitVisible(t, true)
	select {
	case h := <-hashes:
		if h != "#/tasks/x" {
			t.Errorf("開いた画面 = %q", h)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("通知の画面を開きません")
	}
}

const (
	notificationsIface = "org.freedesktop.Notifications"
	notificationsPath  = "/org/freedesktop/Notifications"
)

// notificationServer は、通知を出す側(org.freedesktop.Notifications)のふりをする。
type notificationServer struct {
	sent chan notification
	mu   sync.Mutex
	last uint32
}

type notification struct {
	id            uint32
	summary, body string
	actions       []string
}

func (n *notificationServer) GetCapabilities() ([]string, *dbus.Error) {
	return []string{"actions", "body"}, nil
}

func (n *notificationServer) Notify(_ string, _ uint32, _, summary, body string, actions []string, _ map[string]dbus.Variant, _ int32) (uint32, *dbus.Error) {
	n.mu.Lock()
	n.last++
	id := n.last
	n.mu.Unlock()
	n.sent <- notification{id: id, summary: summary, body: body, actions: actions}
	return id, nil
}

func (n *notificationServer) CloseNotification(uint32) *dbus.Error { return nil }

func (n *notificationServer) GetServerInformation() (string, string, string, string, *dbus.Error) {
	return "test", "test", "1", "1.2", nil
}

func startNotifications(t *testing.T, conn *dbus.Conn) *notificationServer {
	t.Helper()
	n := &notificationServer{sent: make(chan notification, 4)}
	if err := conn.Export(n, notificationsPath, notificationsIface); err != nil {
		t.Fatal(err)
	}
	if reply, err := conn.RequestName(notificationsIface, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName: %v %v", reply, err)
	}
	return n
}

// desktopSession は、テストのためだけの X の画面(Xvfb)と D-Bus のセッションを用意し、アプリに渡す環境変数と D-Bus の接続を返す。
// 画面を出すための GTK・WebKitGTK・Xvfb がなければ飛ばす。ただし CI では飛ばさず失敗にする。
func desktopSession(t *testing.T) ([]string, *dbus.Conn) {
	t.Helper()
	var missing []string
	for _, lib := range []string{"libgtk-4.so.1", "libwebkitgtk-6.0.so.4"} {
		if h, err := purego.Dlopen(lib, purego.RTLD_LAZY); err != nil {
			missing = append(missing, lib)
		} else {
			purego.Dlclose(h)
		}
	}
	for _, cmd := range []string{"Xvfb", "dbus-daemon"} {
		if _, err := exec.LookPath(cmd); err != nil {
			missing = append(missing, cmd)
		}
	}
	if len(missing) > 0 {
		msg := fmt.Sprintf("画面のテストに要るものがありません: %v (Debian/Ubuntu では apt install libgtk-4-1 libwebkitgtk-6.0-4 xvfb dbus)", missing)
		if os.Getenv("CI") != "" {
			t.Fatal(msg)
		}
		t.Skip(msg)
	}

	display := firstLine(t, exec.Command("Xvfb", "-displayfd", "1", "-screen", "0", "1280x800x24", "-nolisten", "tcp"))
	address := firstLine(t, exec.Command("dbus-daemon", "--session", "--nofork", "--print-address"))
	conn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })

	home := t.TempDir()
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"DISPLAY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS", "HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", helperEnv}, name)
	})
	return append(env,
		"DISPLAY=:"+display,
		"DBUS_SESSION_BUS_ADDRESS="+address,
		"HOME="+home,
		"GTK_A11Y=none",
	), conn
}

// firstLine は cmd を動かし、それが標準出力に出す最初の行を返す。cmd はテストの終わりに止める。
func firstLine(t *testing.T, cmd *exec.Cmd) string {
	t.Helper()
	r, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(r).ReadString('\n')
		line <- strings.TrimSpace(s)
	}()
	select {
	case s := <-line:
		if s == "" {
			t.Fatalf("%s が何も出しません", cmd.Path)
		}
		return s
	case <-time.After(10 * time.Second):
		t.Fatalf("%s が起動しません", cmd.Path)
		return ""
	}
}

// watcher は、トレイを映す側(StatusNotifierWatcher)のふりをする。
type watcher struct {
	items chan string
	props *prop.Properties
}

func (w *watcher) RegisterStatusNotifierItem(sender dbus.Sender, _ string) *dbus.Error {
	w.items <- string(sender)
	return nil
}

func startWatcher(t *testing.T, conn *dbus.Conn) *watcher {
	t.Helper()
	const iface, path = "org.kde.StatusNotifierWatcher", "/StatusNotifierWatcher"
	w := &watcher{items: make(chan string, 1)}
	if err := conn.Export(w, path, iface); err != nil {
		t.Fatal(err)
	}
	props, err := prop.Export(conn, path, prop.Map{iface: {
		"IsStatusNotifierHostRegistered": {Value: true, Writable: true, Emit: prop.EmitTrue},
	}})
	if err != nil {
		t.Fatal(err)
	}
	w.props = props
	if reply, err := conn.RequestName(iface, dbus.NameFlagDoNotQueue); err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName: %v %v", reply, err)
	}
	return w
}

// helperProcess はアプリを動かしている別のプロセス。
type helperProcess struct {
	cmd    *exec.Cmd
	stdin  io.Writer
	lines  chan string
	exited chan error
}

func startHelper(t *testing.T, env []string, url string) *helperProcess {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(env, helperEnv+"="+url)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &helperProcess{cmd: cmd, stdin: stdin, lines: make(chan string, 16), exited: make(chan error, 1)}
	go func() {
		s := bufio.NewScanner(stdout)
		for s.Scan() {
			if line, ok := strings.CutPrefix(s.Text(), reply); ok {
				h.lines <- line
			}
		}
		h.exited <- cmd.Wait()
	}()
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			<-h.exited
		}
	})
	return h
}

func (h *helperProcess) expect(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-h.lines:
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	case err := <-h.exited:
		t.Fatalf("アプリが終わりました: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatalf("%q が来ません", want)
	}
}

func (h *helperProcess) send(t *testing.T, command, want string) {
	t.Helper()
	if _, err := io.WriteString(h.stdin, command+"\n"); err != nil {
		t.Fatal(err)
	}
	h.expect(t, want)
}

// waitVisible は窓が見えるかどうかが want になるのを待つ。窓は閉じる知らせのあとに少し遅れて隠れる。
func (h *helperProcess) waitVisible(t *testing.T, want bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		io.WriteString(h.stdin, "visible\n")
		select {
		case got := <-h.lines:
			if got == fmt.Sprint(want) {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("答えがありません")
		}
	}
	t.Fatalf("窓が見えるか = %v になりません", want)
}

// trayMenu はトレイのメニュー(com.canonical.dbusmenu)。
type trayMenu struct{ obj dbus.BusObject }

type menuItem struct {
	ID       int32
	Props    map[string]dbus.Variant
	Children []dbus.Variant
}

// items はメニューの項目を、区切りを除いて並びのとおりに返す。
func (m trayMenu) items(t *testing.T) []menuItem {
	t.Helper()
	var revision uint32
	var root menuItem
	if err := m.obj.Call("com.canonical.dbusmenu.GetLayout", 0, int32(0), int32(-1), []string{}).Store(&revision, &root); err != nil {
		t.Fatal(err)
	}
	var items []menuItem
	for _, v := range root.Children {
		var item menuItem
		if err := dbus.Store([]any{v.Value()}, &item); err != nil {
			t.Fatal(err)
		}
		if item.Props["type"].Value() != "separator" {
			items = append(items, item)
		}
	}
	return items
}

func (m trayMenu) labels(t *testing.T) []string {
	t.Helper()
	var labels []string
	for _, item := range m.items(t) {
		labels = append(labels, fmt.Sprint(item.Props["label"].Value()))
	}
	return labels
}

func (m trayMenu) item(t *testing.T, label string) menuItem {
	t.Helper()
	for _, item := range m.items(t) {
		if item.Props["label"].Value() == label {
			return item
		}
	}
	t.Fatalf("メニューに %q がありません", label)
	return menuItem{}
}

func (m trayMenu) click(t *testing.T, label string) {
	t.Helper()
	id := m.item(t, label).ID
	if call := m.obj.Call("com.canonical.dbusmenu.Event", 0, id, "clicked", dbus.MakeVariant(""), uint32(0)); call.Err != nil {
		t.Fatal(call.Err)
	}
}

func (m trayMenu) waitToggle(t *testing.T, label string, want int32) {
	t.Helper()
	var got any
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if got = m.item(t, label).Props["toggle-state"].Value(); got == want {
			return
		}
	}
	t.Fatalf("%q の印 = %v, want %v", label, got, want)
}

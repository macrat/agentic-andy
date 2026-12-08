// Package app は Agentic Andy の中心。タスク・承認・実行・スケジュール・コーディネーターをまとめ、
// 画面(GUI)と CLI はこのパッケージだけを通して操作する。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/ops/ai"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/ops/mcp"
	"github.com/macrat/agentic-andy/internal/ops/pdf"
	"github.com/macrat/agentic-andy/internal/secret"
	"github.com/macrat/agentic-andy/internal/store"
)

// Options は App を開く条件。
type Options struct {
	DataDir string
	// Secrets は秘密情報の保存先。nil なら OS のキーチェーン。
	Secrets secret.Store
	Log     *slog.Logger
}

// App は開いているデータフォルダ。
type App struct {
	dir  string // データフォルダ
	db   *store.DB
	keys secret.Store
	bus  *Bus
	ops  engine.Catalog
	log  *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	bgMu   sync.Mutex // goBackground が閉じ始めたかを見てから wg に数えるまでを、Close と重ねない

	mu       sync.Mutex
	active   map[string]*activeRun
	starting map[string]bool // 記録する前の、始めている途中の実行(作業フォルダを片付けない)。mu で守る
	// lifecycle は、実行を始める・終える・中止する・アプリを閉じるのを一つずつにする。
	lifecycle sync.Mutex
	closed    bool           // andy.db を閉じた。lifecycle で守る
	deleting  map[string]int // 削除している途中のタスク(実行を始めない)。lifecycle で守る
	// alertMu は、知らせを足す・閉じるのと、それを画面に伝えるのを一つずつにする(伝わる順番が入れ替わらないように)。
	alertMu sync.Mutex
	alerts  []string // alertMu で守る

	coord    *coordinator
	deciding decisions
}

// Open はデータフォルダを開く。バックグラウンドの処理(スケジュールや実行の再開)は Start で始める。
func Open(opts Options) (*App, error) {
	db, err := store.Open(opts.DataDir)
	if err != nil {
		return nil, err
	}
	unreadable, err := carryOverPause(db)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("一時停止の設定を引き継げません: %w", err)
	}
	keys := opts.Secrets
	if keys == nil {
		keys = secret.NewKeychain(opts.DataDir)
	}
	lg := opts.Log
	if lg == nil {
		lg = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{dir: opts.DataDir, db: db, keys: keys, bus: &Bus{}, ops: Catalog(), log: lg,
		ctx: ctx, cancel: cancel, active: map[string]*activeRun{}, starting: map[string]bool{}, deleting: map[string]int{}}
	a.coord = newCoordinator(a)
	if db.Exposed != nil {
		a.Alert("データフォルダのファイルシステムでは、andy.db をほかの利用者から読めないようにできません(本人だけが使えるドライブにデータフォルダを置いてください)", db.Exposed)
	}
	if unreadable != nil {
		a.Alert("設定を読めないので、一時停止しています(設定を確かめて保存し直し、一時停止を外してください)", unreadable)
	}
	return a, nil
}

// Catalog はシナリオで使える操作のすべて。
func Catalog() engine.Catalog {
	c := engine.Catalog{}
	for _, ops := range [][]*engine.Op{core.Ops(), browser.Ops(), pdf.Ops(), mcp.Ops(), ai.Ops()} {
		c.Add(ops...)
	}
	return c
}

// Start はスケジュール・監視フォルダ・止まっていた実行の再開・古い記録の削除を始める。
func (a *App) Start() error {
	if err := a.recoverRuns(); err != nil {
		return err
	}
	a.goBackground(a.schedule)
	a.goBackground(a.cleanupLoop)
	return nil
}

// goBackground は、Close が待つ処理を始める。閉じ始めたあとは始めず、false を返す。
func (a *App) goBackground(fn func(context.Context)) bool {
	a.bgMu.Lock()
	defer a.bgMu.Unlock()
	if a.ctx.Err() != nil {
		return false
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		fn(a.ctx)
	}()
	return true
}

// Close はバックグラウンドの処理を止めて、データフォルダを閉じる。実行中のものは止まった位置から次回再開する。
func (a *App) Close() error {
	a.lifecycle.Lock()
	a.cancel()
	a.lifecycle.Unlock()
	a.mu.Lock()
	for _, r := range a.active {
		r.stop()
	}
	a.mu.Unlock()
	a.bgMu.Lock() // 閉じ始める前に始めかけた goBackground が、数え終えるのを待つ
	a.bgMu.Unlock()
	a.wg.Wait()
	// 待っている実行や、失敗して対応を待つ実行が持ち続けているブラウザなども閉じる(作業フォルダは再開のために残す)。
	a.mu.Lock()
	ids := slices.Collect(maps.Keys(a.active))
	a.mu.Unlock()
	for _, id := range ids {
		a.release(id, false)
	}
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	a.closed = true
	return a.db.Close()
}

// Settings は設定画面の内容。API キーはキーチェーンに置き、ここには入れない。
type Settings struct {
	Connections  []engine.Connection `json:"connections"`
	Coordinator  string              `json:"coordinator"`  // 接続名/モデル名
	Investigator string              `json:"investigator"` // 接続名/モデル名。空ならコーディネーターと同じ
	ArtifactDays int                 `json:"artifactDays"`
	RunDays      int                 `json:"runDays"`
}

const (
	settingsKey = "settings"
	pausedKey   = "paused"
)

// DefaultSettings は、まだ保存していないときの設定。
func DefaultSettings() *Settings {
	return &Settings{ArtifactDays: 365, RunDays: 30, Connections: []engine.Connection{}}
}

func (a *App) Settings() (*Settings, error) {
	s := DefaultSettings()
	if _, err := a.db.GetSetting(settingsKey, s); err != nil {
		return nil, err
	}
	return s, nil
}

// SavedButError は、設定は保存したが、そのあとの片付けができなかったこと。
type SavedButError struct{ Err error }

func (e *SavedButError) Error() string { return "設定は保存しましたが、" + e.Err.Error() }
func (e *SavedButError) Unwrap() error { return e.Err }

// SaveSettings は設定を保存し、消した接続の API キーを消す。接続の API キーは SetConnectionKey で別に保存する。
func (a *App) SaveSettings(s *Settings) error {
	if s.ArtifactDays < 1 || s.RunDays < 1 {
		return errors.New("残す日数は 1 日以上にしてください")
	}
	seen := map[string]bool{}
	for _, c := range s.Connections {
		if c.Name == "" || seen[c.Name] {
			return fmt.Errorf("接続の名前 %q が空か、重複しています", c.Name)
		}
		seen[c.Name] = true
		if !slices.Contains(Providers, c.Provider) {
			return fmt.Errorf("接続 %s の種類 %q は使えません", c.Name, c.Provider)
		}
		if c.Provider == llm.ProviderOpenAICompatible && c.BaseURL == "" {
			return fmt.Errorf("接続 %s には URL が必要です", c.Name)
		}
	}
	for _, ref := range []string{s.Coordinator, s.Investigator} {
		if ref == "" {
			continue
		}
		conn, _, err := ai.SplitModel(ref)
		if err != nil {
			return err
		}
		if !seen[conn] {
			return fmt.Errorf("接続 %s がありません", conn)
		}
	}
	// 前の設定を読めなくても保存する(保存し直すのが、読めない設定を直す方法なので)。
	var errs []error
	old, err := a.Settings()
	if err != nil {
		old = &Settings{}
		errs = append(errs, fmt.Errorf("前の設定を読めないので、消した接続の API キーをキーチェーンから消せていないかもしれません: %w", err))
	}
	if err := a.db.SetSetting(settingsKey, s); err != nil {
		return err
	}
	a.bus.Publish(TopicSettings, nil)
	for _, c := range old.Connections {
		if !seen[c.Name] {
			if err := a.keys.Delete(secret.ConnectionAccount(c.Name)); err != nil {
				errs = append(errs, fmt.Errorf("消した接続 %s の API キーを消せません: %w", c.Name, err))
			}
		}
	}
	if len(errs) > 0 {
		return &SavedButError{Err: errors.Join(errs...)}
	}
	return nil
}

// Providers は接続の種類。LLM のプロバイダーと、Jev の typesafe。
var Providers = append(slices.Clone(llm.Providers), ai.ProviderJev)

// SetConnectionKey は接続の API キーをキーチェーンに保存する。
func (a *App) SetConnectionKey(name, key string) error {
	return a.keys.Set(secret.ConnectionAccount(name), key)
}

// HasConnectionKey は接続の API キーが保存されているか。値は返さない。
func (a *App) HasConnectionKey(name string) (bool, error) {
	_, err := a.keys.Get(secret.ConnectionAccount(name))
	if errors.Is(err, secret.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Paused は、スケジュールと監視フォルダによる起動を止めているか。
func (a *App) Paused() (bool, error) {
	var paused bool
	_, err := a.db.GetSetting(pausedKey, &paused)
	return paused, err
}

// carryOverPause は、設定の中に一時停止を置いていたころの andy.db の一時停止を pausedKey に移す(一度だけ)。
// 設定を保存すると古い値は消えるので、開いたときに移す。古い設定を読めなければ、勝手に動かさないよう一時停止にして、
// 読めなかったエラーを unreadable で返す(設定を保存し直せば直るので、起動は止めない)。
func carryOverPause(db *store.DB) (unreadable, err error) {
	var paused bool
	found, err := db.GetSetting(pausedKey, &paused)
	switch {
	case found && err != nil: // 一時停止の値が壊れている。勝手に動かさないよう一時停止にする
		return err, db.SetSetting(pausedKey, true)
	case found || err != nil:
		return nil, err
	}
	var old struct {
		Paused bool `json:"paused"`
	}
	if _, unreadable = db.GetSetting(settingsKey, &old); unreadable != nil {
		old.Paused = true
	}
	return unreadable, db.SetSetting(pausedKey, old.Paused)
}

// SetPaused はスケジュールと監視フォルダによる起動を止める・再開する。
func (a *App) SetPaused(paused bool) error {
	a.lifecycle.Lock()
	defer a.lifecycle.Unlock()
	if a.closed { // 画面からの切り替えが、閉じたあとに届いた
		return errClosing
	}
	if err := a.db.SetSetting(pausedKey, paused); err != nil {
		return err
	}
	a.bus.Publish(TopicSettings, nil)
	return nil
}

// services は操作から使う engine.Services。データストアとアーティファクトは andy.db のものをそのまま使う。
type services struct {
	*store.DB
	a *App
}

func newServices(a *App) services { return services{a.db, a} }

func (s services) Secret(origin, name string) (string, error) {
	v, err := s.a.keys.Get(secret.Account(origin, name))
	if errors.Is(err, secret.ErrNotFound) {
		return "", fmt.Errorf("秘密情報 %s %s がありません。設定画面かチャットで入力してください", origin, name)
	}
	return v, err
}

func (s services) PostChat(taskID, text string) error {
	from := "単発実行"
	if taskID != "" {
		from = "タスク「" + s.a.taskTitle(taskID) + "」"
	}
	return s.a.post(from + "からのメッセージ:\n\n" + text)
}

func (s services) Connection(name string) (*engine.Connection, error) {
	st, err := s.a.Settings()
	if err != nil {
		return nil, err
	}
	for _, c := range st.Connections {
		if c.Name == name {
			key, err := s.a.keys.Get(secret.ConnectionAccount(name))
			if err != nil && !errors.Is(err, secret.ErrNotFound) {
				return nil, err
			}
			c.APIKey = key
			return &c, nil
		}
	}
	return nil, fmt.Errorf("接続 %s が設定にありません", name)
}

// cleanupLoop は、起動時と 1 日ごとに Cleanup する。
func (a *App) cleanupLoop(ctx context.Context) {
	for {
		if err := a.Cleanup(); err != nil {
			a.Alert("古い記録を片付けられません", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// Cleanup は前のバージョンのアーティファクトを今の置き方へ移し、保存期間を過ぎた実行の記録とアーティファクト、
// 終わった実行の作業フォルダを消す。
func (a *App) Cleanup() error {
	var moveErr error
	if err := a.db.MoveOldArtifacts(); err != nil {
		moveErr = fmt.Errorf("前のバージョンのアーティファクトを移せません: %w", err)
	}
	if err := a.removeWorkDirs(); err != nil {
		moveErr = errors.Join(moveErr, fmt.Errorf("終わった実行の作業フォルダを消せません: %w", err))
	}
	s, err := a.Settings()
	if err != nil {
		return errors.Join(moveErr, err)
	}
	now := time.Now()
	if _, err := a.db.DeleteRunsBefore(now.AddDate(0, 0, -s.RunDays)); err != nil {
		return errors.Join(moveErr, err)
	}
	_, err = a.db.DeleteArtifactsBefore(now.AddDate(0, 0, -s.ArtifactDays))
	return errors.Join(moveErr, err)
}

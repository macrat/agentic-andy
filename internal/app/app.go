// Package app は Agentic Andy の中心。タスク・承認・実行・スケジュール・コーディネーターをまとめ、
// 画面(GUI)と CLI はこのパッケージだけを通して操作する。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/engine"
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
	// HTTPClient は LLM の接続に使う。nil なら既定のもの。
	HTTPClient *http.Client
	Log        *slog.Logger
}

// App は開いているデータフォルダ。
type App struct {
	DB   *store.DB
	Keys secret.Store
	Bus  *Bus
	Ops  engine.Catalog
	log  *slog.Logger
	http *http.Client

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	active map[string]*activeRun

	coord *coordinator
}

// Open はデータフォルダを開く。バックグラウンドの処理(スケジュールや実行の再開)は Start で始める。
func Open(opts Options) (*App, error) {
	db, err := store.Open(opts.DataDir)
	if err != nil {
		return nil, err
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
	a := &App{DB: db, Keys: keys, Bus: &Bus{}, Ops: Catalog(), log: lg, http: opts.HTTPClient,
		ctx: ctx, cancel: cancel, active: map[string]*activeRun{}}
	a.coord = newCoordinator(a)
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

func (a *App) goBackground(fn func(context.Context)) {
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		fn(a.ctx)
	}()
}

// Close はバックグラウンドの処理を止めて、データフォルダを閉じる。実行中のものは止まった位置から次回再開する。
func (a *App) Close() error {
	a.cancel()
	a.mu.Lock()
	for _, r := range a.active {
		r.stop(true)
	}
	a.mu.Unlock()
	a.wg.Wait()
	return a.DB.Close()
}

// Settings は設定画面の内容。API キーはキーチェーンに置き、ここには入れない。
type Settings struct {
	Connections  []engine.Connection `json:"connections"`
	Coordinator  string              `json:"coordinator"`  // 接続名/モデル名
	Investigator string              `json:"investigator"` // 接続名/モデル名。空ならコーディネーターと同じ
	ArtifactDays int                 `json:"artifactDays"`
	RunDays      int                 `json:"runDays"`
	Paused       bool                `json:"paused"`
}

const settingsKey = "settings"

func (a *App) Settings() (*Settings, error) {
	s := &Settings{ArtifactDays: 365, RunDays: 30, Connections: []engine.Connection{}}
	if _, err := a.DB.GetSetting(settingsKey, s); err != nil {
		return nil, err
	}
	return s, nil
}

// SaveSettings は設定を保存する。接続の API キーは SetConnectionKey で別に保存する。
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
		if c.Provider == "openai-compatible" && c.BaseURL == "" {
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
	old, err := a.Settings()
	if err != nil {
		return err
	}
	// 一時停止は SetPaused だけで切り替える(画面で設定を開いている間に一時停止を切り替えても、保存で戻さないため)。
	s.Paused = old.Paused
	if err := a.DB.SetSetting(settingsKey, s); err != nil {
		return err
	}
	for _, c := range old.Connections {
		if !seen[c.Name] {
			_ = a.Keys.Delete(secret.ConnectionAccount(c.Name))
		}
	}
	a.Bus.Publish(TopicSettings, nil)
	return nil
}

// Providers は接続の種類。typesafe は Jev。
var Providers = []string{"openai", "anthropic", "google", "openai-compatible", "typesafe"}

// SetConnectionKey は接続の API キーをキーチェーンに保存する。
func (a *App) SetConnectionKey(name, key string) error {
	return a.Keys.Set(secret.ConnectionAccount(name), key)
}

// HasConnectionKey は接続の API キーが保存されているか。値は返さない。
func (a *App) HasConnectionKey(name string) bool {
	_, err := a.Keys.Get(secret.ConnectionAccount(name))
	return err == nil
}

// SetPaused はスケジュールと監視フォルダによる起動を止める・再開する。
func (a *App) SetPaused(paused bool) error {
	s, err := a.Settings()
	if err != nil {
		return err
	}
	s.Paused = paused
	if err := a.DB.SetSetting(settingsKey, s); err != nil {
		return err
	}
	a.Bus.Publish(TopicSettings, nil)
	return nil
}

// services は操作から使う engine.Services。
type services struct{ a *App }

func (s services) Secret(origin, name string) (string, error) {
	v, err := s.a.Keys.Get(secret.Account(origin, name))
	if errors.Is(err, secret.ErrNotFound) {
		return "", fmt.Errorf("秘密情報 %s %s がありません。設定画面かチャットで入力してください", origin, name)
	}
	return v, err
}

func (s services) StoreGet(key string) (any, bool, error) { return s.a.DB.StoreGet(key) }
func (s services) StoreSet(key string, v any) error       { return s.a.DB.StoreSet(key, v) }
func (s services) StoreDelete(key string) error           { return s.a.DB.StoreDelete(key) }
func (s services) StoreList(prefix string) ([]string, error) {
	return s.a.DB.StoreList(prefix)
}
func (s services) ArtifactSave(name string, data []byte, taskID string) error {
	return s.a.DB.ArtifactSave(name, data, taskID)
}
func (s services) ArtifactRead(name string) ([]byte, error) { return s.a.DB.ArtifactRead(name) }
func (s services) ArtifactList(prefix string) ([]engine.ArtifactInfo, error) {
	return s.a.DB.ArtifactList(prefix)
}

func (s services) Connection(name string) (*engine.Connection, error) {
	st, err := s.a.Settings()
	if err != nil {
		return nil, err
	}
	for _, c := range st.Connections {
		if c.Name == name {
			key, err := s.a.Keys.Get(secret.ConnectionAccount(name))
			if err != nil && !errors.Is(err, secret.ErrNotFound) {
				return nil, err
			}
			c.APIKey = key
			return &c, nil
		}
	}
	return nil, fmt.Errorf("接続 %s が設定にありません", name)
}

// cleanupLoop は保存期間を過ぎた実行の記録とアーティファクトを、起動時と 1 日ごとに消す。
func (a *App) cleanupLoop(ctx context.Context) {
	for {
		if err := a.Cleanup(); err != nil {
			a.log.Error("古い記録を消せません", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// Cleanup は保存期間を過ぎた実行の記録とアーティファクトを消す。
func (a *App) Cleanup() error {
	s, err := a.Settings()
	if err != nil {
		return err
	}
	now := time.Now()
	if _, err := a.DB.DeleteRunsBefore(now.AddDate(0, 0, -s.RunDays)); err != nil {
		return err
	}
	_, err = a.DB.DeleteArtifactsBefore(now.AddDate(0, 0, -s.ArtifactDays))
	return err
}

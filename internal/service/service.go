// Package service は常駐して、タスクの下書き・承認・起動と、実行の再開・記録を受け持つ。
// GUI と CLI は api パッケージの HTTP API を通して、コーディネーターは直接これを使う。
package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/investigate"
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/runner"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/secrets"
	"github.com/macrat/agentic-andy/internal/store"
)

var (
	// ErrNotFound は指したものがないこと。
	ErrNotFound = store.ErrNotFound
	// ErrConflict は今の状態ではできないこと。
	ErrConflict = errors.New("今の状態ではできません")
)

// Options はサービスの作り方。
type Options struct {
	// Dir はデータを置くフォルダ。andy.db と、実行ごとの状態 runs/ とアーティファクト artifacts/ を置く。
	Dir string
	// TempDir は実行ごとの作業フォルダを置くフォルダ。中のものは、終わったか消えた実行のものなら開いたときに消すので、
	// データのフォルダごとに分け、ほかのものを置かない。空なら OS の一時ファイルのフォルダの中に、データのフォルダごとに作る。
	TempDir string
	Secrets secrets.Store
	// Families はシナリオで使える操作の種類。
	Families []op.Family
	Logger   *slog.Logger
	// Sleep は待つステップの待ち方。nil なら実時間で待つ。テストで差し替える。
	Sleep func(ctx context.Context, until time.Time) error
	// MaxRuns は同時に動かす実行の数の上限。ゼロなら defaultMaxRuns。待つステップで待っている実行は数えない。
	MaxRuns int
	// WatchInterval は、タスクが見張るフォルダのファイルを数える間隔。ゼロなら 5 秒。
	// 書き込みが落ち着いたと見るのは、続けて 2 回数えて変わらなかったとき。
	WatchInterval time.Duration
	// Investigate は失敗した実行を調べる。nil なら調べない。
	Investigate func(ctx context.Context, in investigate.Input) (investigate.Report, error)
	// Announce は終わった調査を、コーディネーターとの会話に足す発言(利用者に直すかを聞くもの)にする。
	// 同じ失敗を前に調べていて結果を使い回したとき(RepeatOf がある)にも呼ぶ。nil なら会話に足さない。
	Announce func(v Investigation) (json.RawMessage, error)
	// Report は、自動の起動で始めたタスク task の実行 run が終わり切ったことを、結果を知らせるコーディネーターの発言にする。nil なら会話に足さない。
	Report func(task, run string) (json.RawMessage, error)
	// Notify は、利用者に知らせたいこと(失敗と承認待ち)を OS の通知などで知らせる。待たずに返す。nil なら知らせない。
	Notify func(n Notice)
}

// Notice は利用者に知らせたいこと。
type Notice struct {
	Kind NoticeKind
	Task string
	// Run は、失敗の知らせのときの実行。
	Run string
	// Message は失敗の理由。
	Message string
}

// NoticeKind は知らせの種類。
type NoticeKind string

const (
	// NoticeFailed は、試しではない実行が失敗したこと。
	NoticeFailed NoticeKind = "failed"
	// NoticeApproval は、タスクの下書きが承認を待っていること。
	NoticeApproval NoticeKind = "approval"
)

// defaultMaxRuns は同時に動かす実行の数の既定の上限。実行ごとにブラウザを開くので、そのメモリと相手のサイトへの負荷で決める。
const defaultMaxRuns = 4

// Service は常駐するサービス。状態は関心ごとに分け、それぞれが自分のロックで守る。
type Service struct {
	dir     string
	tempDir string
	store   *store.Store
	secrets secrets.Store
	catalog *op.Catalog
	schema  map[string]any
	log     *slog.Logger
	sleep   func(ctx context.Context, until time.Time) error
	report  func(task, run string) (json.RawMessage, error)
	notify  func(n Notice)
	// slots は動いている実行の数を MaxRuns までに抑える。動かす間は 1 つ入れ、待つステップの間は空ける。
	slots chan struct{}

	// ctx はサービスを閉じると切れる。裏で動くものはすべて wg で待つ。
	ctx  context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	tasks          taskCache
	runs           runSet
	triggers       triggerSet
	events         hub
	investigations investigations
}

// Open はサービスを作る。終わっていなかった実行を続きから動かし、終わっていなかった調査を調べ直し、
// 有効なタスクの自動の起動を設定する。
func Open(opts Options) (*Service, error) {
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tempDir := opts.TempDir
	if tempDir == "" {
		sum := sha256.Sum256([]byte(dir))
		tempDir = filepath.Join(os.TempDir(), "agentic-andy-"+hex.EncodeToString(sum[:6]))
	}
	if err := privateDir(tempDir); err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "andy.db"))
	if err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, stop := context.WithCancel(context.Background())
	catalog := op.NewCatalog(append(slices.Clone(opts.Families), runRetention.family, artifactRetention.family)...)
	s := &Service{
		dir:     dir,
		tempDir: tempDir,
		store:   st,
		secrets: opts.Secrets,
		catalog: catalog,
		schema:  scenario.Schema(catalog),
		log:     cmp.Or(opts.Logger, slog.Default()),
		sleep:   opts.Sleep,
		report:  opts.Report,
		notify:  opts.Notify,
		slots:   make(chan struct{}, cmp.Or(opts.MaxRuns, defaultMaxRuns)),
		ctx:     ctx,
		stop:    stop,

		triggers:       newTriggerSet(cmp.Or(opts.WatchInterval, 5*time.Second)),
		investigations: newInvestigations(opts.Investigate, opts.Announce),
	}
	if s.sleep == nil {
		s.sleep = runner.SleepUntil
	}
	if err := s.start(); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// start は、残ったファイルを片付け、終わっていなかった実行と調査を続け、有効なタスクの自動の起動を設定する。
func (s *Service) start() error {
	if err := s.tidy(s.ctx); err != nil {
		return err
	}
	paused, err := s.store.Flag(s.ctx, pausedFlag)
	if err != nil {
		return err
	}
	s.triggers.paused.Store(paused)
	running, err := s.store.Runs(s.ctx, store.RunFilter{States: []store.State{store.Running}})
	if err != nil {
		return err
	}
	for _, r := range running {
		full, err := s.store.Run(s.ctx, r.ID)
		if err != nil {
			return err
		}
		s.launch(full)
	}
	if s.investigations.enabled() {
		pending, err := s.store.PendingInvestigations(s.ctx)
		if err != nil {
			return err
		}
		for _, run := range pending {
			s.investigate(run)
		}
	}
	tasks, err := s.store.Documents(s.ctx, store.Tasks)
	if err != nil {
		return err
	}
	for _, d := range tasks {
		s.schedule(d, false)
	}
	s.triggers.cron.Start()
	s.wg.Go(s.sweepLoop)
	return nil
}

// privateDir は、自分だけが使えるフォルダ d を用意する。
// 一時ファイルのフォルダはほかの利用者と共有のことがあるので、ほかの人が先に作ったものや別の場所へのリンクは使わない。
func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(d)
	if err != nil {
		return err
	}
	if !info.IsDir() || !ownedByMe(info) {
		return fmt.Errorf("自分のものではないフォルダは使えません: %s", d)
	}
	return nil
}

// Close は自動の起動と実行を止める。実行は running のまま残り、次に開いたときに続きから動く。
func (s *Service) Close() error {
	<-s.triggers.cron.Stop().Done()
	s.stop()
	s.wg.Wait()
	return s.store.Close()
}

// notice は利用者に知らせる。
func (s *Service) notice(n Notice) {
	if s.notify != nil {
		s.notify(n)
	}
}

// Schema はタスクを書くための JSON Schema。
func (s *Service) Schema() map[string]any { return s.schema }

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/store"
)

var (
	runRetention = newRetention("runs", 30,
		"止まった実行を、最後に状態が変わってから残す日数。過ぎると記録・経過・状態ごと消す(アーティファクトは残す)")
	artifactRetention = newRetention("artifacts", 365, "アーティファクトを、作ってから残す日数。過ぎると消す")
)

// retention は保持期間の設定の節。
type retention struct {
	family op.Family
	days   int
}

func newRetention(section string, days int, description string) retention {
	return retention{days: days, family: op.Family{
		Section: section,
		SettingsSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"retentionDays": map[string]any{"type": "integer", "minimum": 1, "default": days, "description": description},
			},
		},
	}}
}

// Days は設定の保持期間の日数。設定になければ既定値。
func (r retention) Days(settings map[string]json.RawMessage) int {
	var v struct {
		RetentionDays int `json:"retentionDays"`
	}
	if raw, ok := settings[r.family.Section]; ok && json.Unmarshal(raw, &v) == nil && v.RetentionDays > 0 {
		return v.RetentionDays
	}
	return r.days
}

// sweepInterval は古い実行を消しに行く間隔。
const sweepInterval = time.Hour

// workdir は実行の作業フォルダ。ファイル操作はこの中に限る。
func (s *Service) workdir(run string) string { return filepath.Join(s.tempDir, run) }

// stateDir は、実行が再開のために状態(ブラウザの Cookie など)を置くフォルダ。使う操作が作る。
func (s *Service) stateDir(run string) string { return filepath.Join(s.dir, "runs", run) }

// removeFiles は実行の作業フォルダと状態を消す。
func (s *Service) removeFiles(run string) error {
	return errors.Join(os.RemoveAll(s.workdir(run)), os.RemoveAll(s.stateDir(run)))
}

// resumable は、その状態の実行が続きから動きうるか。続きに使う作業フォルダと状態は残す。
func resumable(state store.State) bool { return state != store.Done && state != store.Skipped }

// tidy は、異常終了などで残った、終わったか消えた実行の作業フォルダと状態を消す。
func (s *Service) tidy(ctx context.Context) error {
	runs, err := s.store.Runs(ctx, store.RunFilter{})
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, r := range runs {
		keep[r.ID] = resumable(r.State)
	}
	var errs []error
	for _, parent := range []string{s.tempDir, filepath.Join(s.dir, "runs")} {
		entries, err := os.ReadDir(parent)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		for _, e := range entries {
			if !keep[e.Name()] {
				errs = append(errs, os.RemoveAll(filepath.Join(parent, e.Name())))
			}
		}
	}
	errs = append(errs, s.tidyArtifacts(ctx))
	return errors.Join(errs...)
}

// sweepLoop は、保持期間を過ぎた実行を開いたときと sweepInterval ごとに消す。
func (s *Service) sweepLoop() {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		if err := s.sweep(s.ctx); err != nil && s.ctx.Err() == nil {
			s.log.Error("古い実行を消せません", "error", err)
		}
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sweep は、保持期間を過ぎた実行とアーティファクトを消す。
func (s *Service) sweep(ctx context.Context) error {
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return err
	}
	return errors.Join(s.sweepRuns(ctx, runRetention.Days(settings)), s.sweepArtifacts(ctx, artifactRetention.Days(settings)))
}

func (s *Service) sweepRuns(ctx context.Context, days int) error {
	ids, err := s.store.StoppedBefore(ctx, time.Now().AddDate(0, 0, -days))
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		// 調べてから消すまでに再開された実行は消さない
		if err := s.deleteRun(ctx, id); err != nil && !errors.Is(err, store.ErrState) {
			errs = append(errs, err)
		}
	}
	if len(ids) > 0 {
		s.log.Info("保持期間を過ぎた実行を消しました", "count", len(ids)-len(errs), "retentionDays", days)
	}
	return errors.Join(errs...)
}

func (s *Service) sweepArtifacts(ctx context.Context, days int) error {
	expired, err := s.store.Artifacts(ctx, store.ArtifactFilter{Before: time.Now().AddDate(0, 0, -days)})
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range expired {
		if err := s.deleteArtifact(ctx, a.Run, a.Name); err != nil && !errors.Is(err, ErrNotFound) {
			errs = append(errs, err)
		}
	}
	if len(expired) > 0 {
		s.log.Info("保持期間を過ぎたアーティファクトを消しました", "count", len(expired)-len(errs), "retentionDays", days)
	}
	return errors.Join(errs...)
}

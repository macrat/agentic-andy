package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/macrat/agentic-andy/internal/store"
)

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
// 終わった実行の作業フォルダを消す。1 つできなくても、ほかは続ける。
func (a *App) Cleanup() error {
	var errs []error
	if err := a.db.MoveOldArtifacts(); err != nil {
		errs = append(errs, fmt.Errorf("前のバージョンのアーティファクトを移せません: %w", err))
	}
	if err := a.removeWorkDirs(); err != nil {
		errs = append(errs, fmt.Errorf("終わった実行の作業フォルダを消せません: %w", err))
	}
	s, err := a.Settings()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	now := time.Now()
	if _, err := a.db.DeleteRunsBefore(now.AddDate(0, 0, -s.RunDays)); err != nil {
		errs = append(errs, err)
	}
	if _, err := a.db.DeleteArtifactsBefore(now.AddDate(0, 0, -s.ArtifactDays)); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// runsDir は、実行の作業フォルダを置くフォルダ。
func (a *App) runsDir() string { return filepath.Join(a.dir, "runs") }

// workDir は実行の作業フォルダ。
func (a *App) workDir(runID string) string { return filepath.Join(a.runsDir(), runID) }

// removeWorkDirs は、終わったのに残っている作業フォルダと、記録の消えた実行の作業フォルダを消す。
// ふだんは実行が終わるときに消すので、消しそこねたものや、実行の途中でタスクごと消したものを片付ける。
// 始めている途中(記録する前)と、動いている実行のものは消さない。
func (a *App) removeWorkDirs() error {
	entries, err := os.ReadDir(a.runsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		id := e.Name()
		a.mu.Lock()
		busy := a.starting[id] || a.active[id] != nil
		a.mu.Unlock()
		if busy {
			continue
		}
		r, err := a.db.Run(id)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			errs = append(errs, err)
			continue
		case r.EndedAt == nil:
			continue
		}
		errs = append(errs, os.RemoveAll(a.workDir(id)))
	}
	return errors.Join(errs...)
}

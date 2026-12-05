package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// scanInterval は監視フォルダを見る間隔。
const scanInterval = 5 * time.Second

// schedule はスケジュールと監視フォルダでタスクを起動する。一時停止中は起動しない。
func (a *App) schedule(ctx context.Context) {
	last := time.Now()
	// sizes は監視フォルダのファイルの前回の大きさ。書き込み中のファイルを渡さないように、大きさが変わらなくなってから渡す。
	sizes := map[string]int64{}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextScan := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s, err := a.Settings()
			if err != nil || s.Paused {
				last = now
				continue
			}
			scan := !now.Before(nextScan)
			if scan {
				nextScan = now.Add(scanInterval)
			}
			a.tick(last, now, scan, sizes)
			last = now
		}
	}
}

func (a *App) tick(last, now time.Time, scan bool, sizes map[string]int64) {
	tasks, err := a.DB.Tasks()
	if err != nil {
		a.log.Error("タスクを読めません", "err", err)
		return
	}
	for _, t := range tasks {
		if !t.Enabled || t.ActiveVersion == 0 {
			continue
		}
		v, err := a.DB.Version(t.ID, t.ActiveVersion)
		if err != nil {
			continue
		}
		var triggers []Trigger
		_ = json.Unmarshal(v.Triggers, &triggers)
		for _, tr := range triggers {
			switch tr.Type {
			case TriggerSchedule:
				if next, ok := tr.Next(last); ok && !next.After(now) {
					a.startLogged(t.ID, map[string]any{"type": TriggerSchedule, "time": next.Format(time.RFC3339)}, "")
				}
			case TriggerFolder:
				if scan {
					a.scanFolder(t.ID, tr.Folder, sizes)
				}
			}
		}
	}
}

func (a *App) startLogged(taskID string, trigger map[string]any, file string) {
	if _, err := a.StartTask(taskID, trigger, file); err != nil {
		a.log.Error("タスクを起動できません", "task", taskID, "err", err)
	}
}

// scanFolder は監視フォルダの、まだ渡していないファイルを 1 つずつ渡して起動する。
func (a *App) scanFolder(taskID, folder string, sizes map[string]int64) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		path := filepath.Join(folder, e.Name())
		key := taskID + "\x00" + path
		prev, ok := sizes[key]
		sizes[key] = info.Size()
		if !ok || prev != info.Size() || time.Since(info.ModTime()) < scanInterval {
			continue
		}
		seen, err := a.DB.FolderSeen(taskID, path, info.Size(), info.ModTime().UnixMilli())
		if err != nil || seen {
			continue
		}
		a.startLogged(taskID, map[string]any{"type": TriggerFolder}, path)
	}
}

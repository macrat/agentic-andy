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
			var next map[string]int64 // 今回見たファイルだけを覚え直す
			if !now.Before(nextScan) {
				nextScan, next = now.Add(scanInterval), map[string]int64{}
			}
			a.tick(last, now, sizes, next)
			if next != nil {
				sizes = next
			}
			last = now
		}
	}
}

// tick は last より後で now までに来たスケジュールのタスクを起動する。next があれば監視フォルダも見て、見たファイルの大きさを next に入れる。
func (a *App) tick(last, now time.Time, sizes, next map[string]int64) {
	active, err := a.DB.ActiveTriggers()
	if err != nil {
		a.log.Error("タスクを読めません", "err", err)
		return
	}
	for taskID, raw := range active {
		var triggers []Trigger
		_ = json.Unmarshal(raw, &triggers)
		for _, tr := range triggers {
			switch tr.Type {
			case TriggerSchedule:
				if at, ok := tr.Next(last); ok && !at.After(now) {
					a.startLogged(taskID, RunTrigger{Type: TriggerSchedule, Time: at.Format(time.RFC3339)}, "")
				}
			case TriggerFolder:
				if next != nil {
					a.scanFolder(taskID, tr.Folder, sizes, next)
				}
			}
		}
	}
}

func (a *App) startLogged(taskID string, trigger RunTrigger, file string) {
	if _, err := a.StartTask(taskID, trigger, file); err != nil {
		a.log.Error("タスクを起動できません", "task", taskID, "err", err)
	}
}

// scanFolder は監視フォルダの、まだ渡していないファイルを 1 つずつ渡して起動する。
func (a *App) scanFolder(taskID, folder string, sizes, next map[string]int64) {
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
		next[key] = info.Size()
		if !ok || prev != info.Size() || time.Since(info.ModTime()) < scanInterval {
			continue
		}
		seen, err := a.DB.FolderSeen(taskID, path, info.Size(), info.ModTime().UnixMilli())
		if err != nil || seen {
			continue
		}
		a.startLogged(taskID, RunTrigger{Type: TriggerFolder}, path)
	}
}

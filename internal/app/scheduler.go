package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// scanInterval は監視フォルダを見る間隔。
const scanInterval = 5 * time.Second

// schedule はスケジュールと監視フォルダでタスクを起動する。一時停止中は起動しない。
func (a *App) schedule(ctx context.Context) {
	last := time.Now()
	sizes := folderFiles{}
	tr := troubles{}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextScan := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			paused, err := a.Paused()
			if tr.check(a, "paused", "一時停止しているかを読めないので、スケジュールと監視フォルダによる起動を止めています", err) || paused {
				last = now
				continue
			}
			var next folderFiles // 今回見たファイルだけを覚え直す
			if !now.Before(nextScan) {
				nextScan, next = now.Add(scanInterval), folderFiles{}
			}
			a.tick(last, now, sizes, next, tr)
			if next != nil {
				sizes = next
			}
			last = now
		}
	}
}

// tick は last より後で now までに来たスケジュールのタスクを起動する。next があれば監視フォルダも見て、見たファイルの大きさを next に入れる。
func (a *App) tick(last, now time.Time, sizes, next folderFiles, tr troubles) {
	active, err := a.db.ActiveTriggers()
	if tr.check(a, "triggers", "スケジュールと監視フォルダのタスクを読めません", err) {
		next.keep(sizes, "") // 見られなかったので、前に見たものを覚えておく
		return
	}
	tr.forget(active)
	for taskID, raw := range active {
		triggers, err := parseTriggers(raw)
		if tr.check(a, taskTrouble+taskID, fmt.Sprintf("タスク「%s」を起動できません", a.taskTitle(taskID)), err) {
			next.keep(sizes, taskID)
			continue
		}
		for _, tr := range triggers {
			switch tr.Type {
			case TriggerSchedule:
				if at, ok := tr.Next(last); ok && !at.After(now) {
					a.start(taskID, RunTrigger{Type: string(TriggerSchedule), Time: at.Format(time.RFC3339)}, "")
				}
			case TriggerFolder:
				if next != nil {
					a.scanFolder(taskID, tr, sizes, next)
				}
			}
		}
	}
}

// troubles は、スケジュールの確認で続いているトラブル。毎秒確かめるので、トラブルが起きたときに一度だけ知らせる
// (知らせを閉じたあとも同じトラブルで知らせ直さない)。
type troubles map[string]bool

// taskTrouble は、タスクごとのトラブルの key の前に付ける。
const taskTrouble = "task\x00"

// forget は、もうスケジュールや監視フォルダで起動しないタスクのトラブルを忘れる。
func (t troubles) forget(active map[string]json.RawMessage) {
	for k := range t {
		if id, ok := strings.CutPrefix(k, taskTrouble); ok {
			if _, ok := active[id]; !ok {
				delete(t, k)
			}
		}
	}
}

// check は err があれば key のトラブルとし、起きたばかりなら知らせる。err があったかを返す。
func (t troubles) check(a *App, key, msg string, err error) bool {
	if err == nil {
		delete(t, key)
		return false
	}
	if !t[key] {
		t[key] = true
		a.Alert(msg, err)
	}
	return true
}

// start はタスクを起動する。起動できなければ、タスクが動かなかったことを利用者に知らせる。
func (a *App) start(taskID string, trigger RunTrigger, file string) {
	if _, err := a.StartTask(taskID, trigger, file); err != nil {
		a.notify(fmt.Sprintf("タスク「%s」を起動できませんでした: %v", a.taskTitle(taskID), err))
	}
}

// notify は、アプリが利用者に知らせることをチャットに出す。出せなければ andy.db を通さずに知らせる。
func (a *App) notify(text string) {
	if err := a.post(text); err != nil {
		a.Alert(text+"(チャットに出せません)", err)
	}
}

// folderFiles は監視フォルダで前回見たファイル(タスクとパスごと)。
// 書き込み中のファイルを渡さないように、大きさが変わらなくなってから渡す。渡したものは andy.db に問い合わせ直さない。
type folderFiles map[fileKey]folderFile

type fileKey struct{ task, path string }

// keep は、タスク taskID(空ならすべて)について前に見たもの sizes を引き継ぐ。
func (next folderFiles) keep(sizes folderFiles, taskID string) {
	if next == nil {
		return
	}
	for k, v := range sizes {
		if taskID == "" || k.task == taskID {
			next[k] = v
		}
	}
}

type folderFile struct {
	size, mtime int64
	handled     bool
	unreadable  bool // 監視フォルダを読めず、利用者に知らせた
}

// scanFolder は監視フォルダの、まだ渡していないファイルを 1 つずつ渡して起動する。
func (a *App) scanFolder(taskID string, tr Trigger, sizes, next folderFiles) {
	folder := tr.Folder
	entries, err := os.ReadDir(folder)
	if err != nil {
		// 読めない間は監視できないので、読めなくなったときに一度だけ知らせる。
		key := fileKey{taskID, folder}
		if !sizes[key].unreadable && !next[key].unreadable { // 同じフォルダを見るトリガーが複数あっても一度だけ
			a.notify(fmt.Sprintf("タスク「%s」の監視フォルダ %s を読めないので、監視できません: %v", a.taskTitle(taskID), folder, err))
		}
		next[key] = folderFile{unreadable: true}
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !tr.matches(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) { // 見ている間に消えたファイルは渡さない
				a.Alert(fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を読めません", a.taskTitle(taskID), e.Name()), err)
			}
			continue
		}
		path := filepath.Join(folder, e.Name())
		key := fileKey{taskID, path}
		cur := folderFile{size: info.Size(), mtime: info.ModTime().UnixMilli()}
		prev, ok := sizes[key]
		if ok && prev.size == cur.size && prev.mtime == cur.mtime {
			cur.handled = prev.handled
		}
		next[key] = cur
		if cur.handled || !ok || prev.size != cur.size || time.Since(info.ModTime()) < scanInterval {
			continue
		}
		seen, err := a.db.FolderSeen(taskID, path, cur.size, cur.mtime)
		if err != nil {
			a.Alert(fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を渡せません", a.taskTitle(taskID), path), err)
			continue
		}
		cur.handled = true
		next[key] = cur
		if seen {
			continue
		}
		_, err = a.StartTask(taskID, RunTrigger{Type: string(TriggerFolder)}, path)
		if errors.Is(err, errClosing) { // 次の起動でまた渡す
			if err := a.db.ForgetFolderFile(taskID, path); err != nil {
				a.Alert(fmt.Sprintf("閉じる途中のため、タスク「%s」に監視フォルダのファイル %s を渡せず、次の起動で渡せるようにもできません", a.taskTitle(taskID), path), err)
			}
			return
		} else if err != nil {
			// 渡せなかったファイルは処理済みにしない。置き直すか次に起動したときに、もう一度渡す。
			msg := fmt.Sprintf("タスク「%s」を監視フォルダのファイル %s で起動できませんでした。ファイルを置き直すと、もう一度渡します: %v", a.taskTitle(taskID), path, err)
			if ferr := a.db.ForgetFolderFile(taskID, path); ferr != nil {
				msg = fmt.Sprintf("タスク「%s」を監視フォルダのファイル %s で起動できませんでした: %v", a.taskTitle(taskID), path, errors.Join(err, ferr))
			}
			a.notify(msg)
		}
	}
}

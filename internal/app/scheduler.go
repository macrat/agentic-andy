package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// scanInterval は監視フォルダを見る間隔。
const scanInterval = 5 * time.Second

// schedule はスケジュールと監視フォルダでタスクを起動する。一時停止中は起動しない。
func (a *App) schedule(ctx context.Context) {
	last := time.Now()
	tr, scan := newTroubles(), newFolderScan()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextScan := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			tr.round()
			paused, err := a.Paused()
			if tr.alert(a, troubleKey{at: "paused"}, "一時停止しているかを読めないので、スケジュールと監視フォルダによる起動を止めています", err) || paused {
				last = now
				continue
			}
			var sc *folderScan
			if !now.Before(nextScan) {
				nextScan, sc = now.Add(scanInterval), scan
				sc.round()
			}
			a.tick(last, now, sc, tr)
			last = now
		}
	}
}

// tick は last より後で now までに来たスケジュールのタスクを起動する。scan があれば監視フォルダも見る。
func (a *App) tick(last, now time.Time, scan *folderScan, tr *troubles) {
	active, err := a.db.ActiveTriggers()
	if tr.alert(a, troubleKey{at: "triggers"}, "スケジュールと監視フォルダのタスクを読めません", err) {
		scan.keep("") // 見られなかったので、前に見たものを覚えておく
		return
	}
	for taskID, raw := range active {
		triggers, err := parseTriggers(raw)
		if tr.alert(a, troubleKey{taskID, "triggers"}, fmt.Sprintf("タスク「%s」を起動できません", a.taskTitle(taskID)), err) {
			scan.keep(taskID)
			continue
		}
		for _, trig := range triggers {
			switch trig.Type {
			case TriggerSchedule:
				if at, ok := trig.Next(last); ok && !at.After(now) {
					a.start(taskID, RunTrigger{Type: string(TriggerSchedule), Time: at.Format(time.RFC3339)}, "")
				}
			case TriggerFolder:
				if scan != nil {
					a.scanFolder(taskID, trig, scan)
				}
			}
		}
	}
}

// troubles は、何度も確かめているトラブル(エラーの文)。確かめるたびに知らせ直さないよう、起きたときと変わったときにだけ
// 知らせる(知らせを閉じたあとも、同じトラブルが続く間は知らせ直さない)。確かめる回(round)ごとに覚え直すので、
// 確かめなくなったトラブルは忘れる。
type troubles struct{ prev, cur map[troubleKey]string }

// troubleKey はトラブルの場所。task はタスクの id(タスクによらなければ空)、at はその中の場所。
type troubleKey struct{ task, at string }

func newTroubles() *troubles {
	return &troubles{prev: map[troubleKey]string{}, cur: map[troubleKey]string{}}
}

// round は次の回を始める。
func (t *troubles) round() { t.prev, t.cur = t.cur, map[troubleKey]string{} }

// keep は、今回確かめられなかったタスク taskID(空ならすべて)のトラブルを前の回から引き継ぐ。
func (t *troubles) keep(taskID string) {
	for k, v := range t.prev {
		if taskID == "" || k.task == taskID {
			t.cur[k] = v
		}
	}
}

// fresh は err を key のトラブルとして覚え、起きたばかりか変わったかを返す(同じ回に同じトラブルを 2 度確かめても 1 度だけ)。
func (t *troubles) fresh(key troubleKey, err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	known := t.prev[key] == text || t.cur[key] == text
	t.cur[key] = text
	return !known
}

// alert は err があれば、起きたばかりか変わったトラブルなら知らせる。err があったかを返す。
func (t *troubles) alert(a *App, key troubleKey, msg string, err error) bool {
	if t.fresh(key, err) {
		a.Alert(msg, err)
	}
	return err != nil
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

// folderScan は、監視フォルダで前回見たもの。
type folderScan struct {
	sizes, next folderFiles
	troubles    *troubles
}

func newFolderScan() *folderScan {
	return &folderScan{next: folderFiles{}, troubles: newTroubles()}
}

// round は次に見る回を始める。前の回で見たものだけを覚え直す。
func (s *folderScan) round() {
	s.sizes, s.next = s.next, folderFiles{}
	s.troubles.round()
}

// keep は、今回見られなかったタスク taskID(空ならすべて)について、前の回で見たものを引き継ぐ。
func (s *folderScan) keep(taskID string) {
	if s == nil {
		return
	}
	for k, v := range s.sizes {
		if taskID == "" || k.task == taskID {
			s.next[k] = v
		}
	}
	s.troubles.keep(taskID)
}

// folderFiles は監視フォルダで見たファイル(タスクとパスごと)。
// 書き込み中のファイルを渡さないように、大きさが変わらなくなってから渡す。渡したものは andy.db に問い合わせ直さない。
type folderFiles map[fileKey]folderFile

type fileKey struct{ task, path string }

type folderFile struct {
	size, mtime int64
	handled     bool
}

// scanFolder は監視フォルダの、まだ渡していないファイルを 1 つずつ渡して起動する。
func (a *App) scanFolder(taskID string, trig Trigger, scan *folderScan) {
	sizes, next, tr := scan.sizes, scan.next, scan.troubles
	folder := trig.Folder
	entries, err := os.ReadDir(folder)
	// 読めない間は監視できないので、読めなくなったときに知らせる(同じフォルダを見るトリガーが複数あっても一度だけ)。
	if tr.fresh(troubleKey{taskID, "folder\x00" + folder}, err) {
		a.notify(fmt.Sprintf("タスク「%s」の監視フォルダ %s を読めないので、監視できません: %v", a.taskTitle(taskID), folder, err))
	}
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !trig.matches(e.Name()) {
			continue
		}
		path := filepath.Join(folder, e.Name())
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) { // 見ている間に消えたファイルは渡さない
			continue
		}
		if tr.alert(a, troubleKey{taskID, "file\x00" + path}, fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を読めません", a.taskTitle(taskID), e.Name()), err) {
			continue
		}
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
		if tr.alert(a, troubleKey{taskID, "seen\x00" + path}, fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を渡せません", a.taskTitle(taskID), path), err) {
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

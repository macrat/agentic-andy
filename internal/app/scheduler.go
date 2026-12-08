package app

import (
	"context"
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
	tr, scan := newTroubles(), newFolderScan()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextScan := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			paused, err := a.Paused()
			if tr.alert(a, troubleKey{at: "paused"}, func() string {
				return "一時停止しているかを読めないので、スケジュールと監視フォルダによる起動を止めています"
			}, err) || paused {
				last = now
				continue
			}
			var sc *folderScan
			if !now.Before(nextScan) {
				nextScan, sc = now.Add(scanInterval), scan
				sc.round()
			}
			read := a.tick(last, now, sc, tr)
			tr.sweep()
			if sc != nil {
				sc.troubles.sweep()
			}
			if read { // 読めなかった間に来たスケジュールは、読めたときに起動する
				last = now
			}
		}
	}
}

// tick は last より後で now までに来たスケジュールのタスクを起動する。scan があれば監視フォルダも見る。
// タスクを読めなかったら false。
func (a *App) tick(last, now time.Time, scan *folderScan, tr *troubles) bool {
	active, err := a.db.ActiveTriggers()
	if tr.alert(a, troubleKey{at: "triggers"}, func() string { return "スケジュールと監視フォルダのタスクを読めません" }, err) {
		// 見られなかったので、前に見たものを覚えておく
		tr.keep(scope{})
		scan.keep(scope{})
		return false
	}
	for taskID, raw := range active {
		triggers, err := parseTriggers(raw)
		if tr.alert(a, troubleKey{taskID, "triggers"}, func() string { return fmt.Sprintf("タスク「%s」を起動できません", a.taskTitle(taskID)) }, err) {
			scan.keep(scope{task: taskID})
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
	return true
}

// troubles は、何度も確かめているトラブル(エラーの文)。確かめるたびに知らせ直さないよう、起きたときと変わったときにだけ
// 知らせる(知らせを閉じたあとも、同じトラブルが続く間は知らせ直さない)。ひととおり確かめたら sweep で、
// 確かめなくなったトラブル(監視しなくなったフォルダなど)を忘れる。
type troubles struct {
	known   map[troubleKey]string
	touched map[troubleKey]bool
}

// troubleKey はトラブルの場所。task はタスクの id(タスクによらなければ空)、at はその中の場所。
type troubleKey struct{ task, at string }

func newTroubles() *troubles {
	return &troubles{known: map[troubleKey]string{}, touched: map[troubleKey]bool{}}
}

// sweep は、前の sweep のあとに確かめなかったトラブルを忘れる。
func (t *troubles) sweep() {
	for k := range t.known {
		if !t.touched[k] {
			delete(t.known, k)
		}
	}
	clear(t.touched)
}

// keep は、今回確かめられなかった範囲 sc のトラブルを覚えておく。
func (t *troubles) keep(sc scope) {
	for k := range t.known {
		kind, path, _ := strings.Cut(k.at, "\x00") // 監視フォルダのトラブルの場所は「種類\x00パス」
		if (kind == folderTrouble && sc.folderIs(k.task, path)) || (kind != folderTrouble && sc.has(k.task, path)) {
			t.touched[k] = true
		}
	}
}

// folderTrouble は、監視フォルダを読めないトラブルの場所の種類。
const folderTrouble = "folder"

// scope は確かめる範囲。task が空ならすべてのタスク、folder が空ならタスクのすべての監視フォルダ。
// match があれば、監視フォルダの中ではその名前のファイルだけ。
type scope struct {
	task, folder string
	match        func(name string) bool
}

// folderIs は、タスク task の監視フォルダ folder が範囲に入るか。
func (s scope) folderIs(task, folder string) bool {
	return (s.task == "" || task == s.task) && (s.folder == "" || folder == s.folder)
}

// has は、タスク task のパス path(監視フォルダの中のファイル)が範囲に入るか。
func (s scope) has(task, path string) bool {
	if s.task != "" && task != s.task {
		return false
	}
	if s.folder != "" && filepath.Dir(path) != s.folder {
		return false
	}
	return s.match == nil || s.match(filepath.Base(path))
}

// fresh は key を確かめた結果 err を覚え、起きたばかりか変わったトラブルかを返す。
func (t *troubles) fresh(key troubleKey, err error) bool {
	t.touched[key] = true
	if err == nil {
		delete(t.known, key)
		return false
	}
	prev, ok := t.known[key]
	t.known[key] = err.Error()
	return !ok || prev != err.Error()
}

// alert は err があれば、起きたばかりか変わったトラブルなら、msg で作った文で知らせる。err があったかを返す。
// 文は知らせるときだけ作る(タスクの名前を andy.db から読むため)。
func (t *troubles) alert(a *App, key troubleKey, msg func() string, err error) bool {
	if t.fresh(key, err) {
		a.Alert(msg(), err)
	}
	return err != nil
}

// start はタスクを起動する。起動できなければ、タスクが動かなかったことを利用者に知らせる。
func (a *App) start(taskID string, trigger RunTrigger, file string) {
	if _, err := a.StartTask(taskID, trigger, file); err != nil && !errors.Is(err, errDeleting) { // 消しているタスクは起動しないだけ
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
}

// keep は、今回見られなかった範囲 sc について、前の回で見たものを引き継ぐ。
func (s *folderScan) keep(sc scope) {
	if s == nil {
		return
	}
	for k, v := range s.sizes {
		if _, seen := s.next[k]; !seen && sc.has(k.task, k.path) {
			s.next[k] = v
		}
	}
	s.troubles.keep(sc)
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
	folder := filepath.Clean(trig.Folder)
	entries, err := os.ReadDir(folder)
	// 読めない間は監視できないので、読めなくなったときに知らせる(同じフォルダを見るトリガーが複数あっても一度だけ)。
	if tr.fresh(troubleKey{taskID, folderTrouble + "\x00" + folder}, err) {
		a.notify(fmt.Sprintf("タスク「%s」の監視フォルダ %s を読めないので、監視できません: %v", a.taskTitle(taskID), folder, err))
	}
	if err != nil {
		scan.keep(scope{taskID, folder, trig.matches}) // 見られなかったので、前に見たものを覚えておく
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !trig.matches(e.Name()) {
			continue
		}
		path := filepath.Join(folder, e.Name())
		key := fileKey{taskID, path}
		if _, seen := next[key]; seen {
			continue // 同じフォルダを見るほかのトリガーで見た
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) { // 見ている間に消えたファイルは渡さない
			continue
		}
		if tr.alert(a, troubleKey{taskID, "file\x00" + path}, func() string {
			return fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を読めません", a.taskTitle(taskID), e.Name())
		}, err) {
			continue
		}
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
		if tr.alert(a, troubleKey{taskID, "seen\x00" + path}, func() string {
			return fmt.Sprintf("タスク「%s」の監視フォルダのファイル %s を渡せません", a.taskTitle(taskID), path)
		}, err) {
			continue
		}
		cur.handled = true
		next[key] = cur
		if seen {
			continue
		}
		_, err = a.StartTask(taskID, RunTrigger{Type: string(TriggerFolder)}, path)
		if errors.Is(err, errDeleting) || errors.Is(err, errClosing) {
			// 消しているタスクには渡さない。閉じる途中なら次の起動で、消せなかったタスクなら次に見たときに渡す。
			cur.handled = false
			next[key] = cur
			if ferr := a.db.ForgetFolderFile(taskID, path); ferr != nil {
				a.Alert(fmt.Sprintf("タスク「%s」に監視フォルダのファイル %s を渡せず、あとで渡せるようにもできません", a.taskTitle(taskID), path), errors.Join(err, ferr))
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

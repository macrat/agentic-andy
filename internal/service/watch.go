package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"time"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/scenario"
	"github.com/macrat/agentic-andy/internal/store"
)

// errWriting は、ファイルを写している間にファイルが変わったこと。書き込みが落ち着いてから写し直す。
var errWriting = errors.New("写している間にファイルが変わりました")

// watcher は 1 つのタスクのフォルダの見張り。
// 見張るファイルを数えるたびに、前に数えたときと大きさも更新日時も同じで(書き込みが落ち着いていて)、
// まだ起動していないファイルで起動する。
type watcher struct {
	s       *Service
	task    string
	trigger *scenario.Trigger
	// seen は、起動を済ませたか見張り始めたときにあったファイル。保存したものと同じ。
	seen map[string]store.Stamp
	// last は前に数えたときのファイル。
	last map[string]store.Stamp
	// reported は知らせたエラー。同じエラーを数えるたびに知らせない。キーはパスで、フォルダそのものは空。
	reported map[string]string
}

// stamp は見張るファイルを数える。
func stamp(w *scenario.Watch) (map[string]store.Stamp, error) {
	root, err := os.OpenRoot(w.Folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	out := map[string]store.Stamp{}
	err = doublestar.GlobWalk(root.FS(), w.Pattern, func(p string, d fs.DirEntry) error {
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			// 数えている間に消えた
			return nil
		} else if err != nil {
			return err
		}
		out[p] = stampOf(info)
		return nil
	}, doublestar.WithFilesOnly(), doublestar.WithFailOnIOErrors())
	return out, err
}

func stampOf(info fs.FileInfo) store.Stamp {
	return store.Stamp{Size: info.Size(), Modified: info.ModTime().UnixNano()}
}

// newWatcher は見張りを用意する。reset なら今あるファイルを起動を済ませたものとし、そうでなければ保存した記録から続ける。
func (s *Service) newWatcher(name string, t *scenario.Trigger, reset bool) (*watcher, error) {
	w := &watcher{s: s, task: name, trigger: t, reported: map[string]string{}}
	if !reset {
		var err error
		w.seen, err = s.store.WatchedFiles(s.ctx, name)
		return w, err
	}
	seen, err := stamp(t.Watch)
	if err != nil {
		w.report("", err)
		seen = map[string]store.Stamp{}
	}
	w.seen = seen
	return w, s.store.ResetWatchedFiles(s.ctx, name, seen)
}

// run は ctx が切れるまで間隔をあけて見張る。
func (w *watcher) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.s.triggers.interval):
		}
		w.poll(ctx)
	}
}

func (w *watcher) poll(ctx context.Context) {
	now, err := stamp(w.trigger.Watch)
	if w.report("", err) {
		return
	}
	for p := range w.seen {
		if _, ok := now[p]; !ok && !w.report(p, w.s.store.ForgetWatchedFile(ctx, w.task, p)) {
			delete(w.seen, p)
		}
	}
	for p, st := range now {
		if seen, ok := w.seen[p]; ok && seen == st {
			continue
		}
		if last, ok := w.last[p]; !ok || last != st {
			continue
		}
		if ctx.Err() != nil || w.s.triggers.paused.Load() {
			break
		}
		if !w.report(p, w.start(ctx, p, st)) {
			w.seen[p] = st
		}
	}
	w.last = now
}

// report は、前と違うエラーなら知らせる。エラーがあれば true。
func (w *watcher) report(key string, err error) bool {
	if err == nil {
		delete(w.reported, key)
		return false
	}
	if msg := err.Error(); w.reported[key] != msg && w.s.ctx.Err() == nil {
		w.reported[key] = msg
		w.s.log.Warn("見張るファイルで起動できません", "task", w.task, "folder", w.trigger.Watch.Folder, "path", key, "error", err)
	}
	return true
}

// start は、見張るファイル p を作業フォルダに写してタスクを動かし始める。
func (w *watcher) start(ctx context.Context, p string, st store.Stamp) error {
	d, err := w.s.store.Document(ctx, store.Tasks, w.task)
	if err != nil {
		return err
	}
	_, err = w.s.startFileRun(ctx, d, w.trigger, p, st, store.Automatic, func(ctx context.Context, r store.Run) error {
		return w.s.store.CreateWatchedRun(ctx, r, p, st)
	})
	return err
}

// trialWatched は、見張るフォルダでいちばん新しいファイルを渡して、タスクの版 d を試しに動かし始める。
func (s *Service) trialWatched(ctx context.Context, d store.Document, t *scenario.Trigger) (string, error) {
	files, err := stamp(t.Watch)
	if err != nil {
		return "", err
	}
	var latest string
	for p, st := range files {
		if latest == "" || st.Modified > files[latest].Modified || (st.Modified == files[latest].Modified && p < latest) {
			latest = p
		}
	}
	if latest == "" {
		return "", fmt.Errorf("見張るフォルダ %s に、試しに渡せる %s のファイルがありません: %w", t.Watch.Folder, t.Watch.Pattern, ErrConflict)
	}
	return s.startFileRun(ctx, d, t, latest, files[latest], store.Trial, s.store.CreateRun)
}

// startFileRun は、見張るフォルダのファイル p を作業フォルダに写し、それを渡すタスクの版 d の実行を create で置いて動かし始める。
// 動かし始められなければ、写したものを消す。
func (s *Service) startFileRun(ctx context.Context, d store.Document, t *scenario.Trigger, p string, st store.Stamp, kind store.Kind,
	create func(context.Context, store.Run) error) (string, error) {
	params := maps.Clone(t.Args)
	params[t.Watch.Param] = p
	r, err := s.newRun(d, params, kind)
	if err != nil {
		return "", err
	}
	if err := copyIn(t.Watch.Folder, p, st, s.workdir(r.ID)); err != nil {
		return "", errors.Join(err, os.RemoveAll(s.workdir(r.ID)))
	}
	if err := create(ctx, r); err != nil {
		return "", errors.Join(err, os.RemoveAll(s.workdir(r.ID)))
	}
	s.begin(ctx, r)
	return r.ID, nil
}

// copyIn はフォルダ folder のファイル p を、作業フォルダ workdir の同じパスに写す。写す前か間にファイルが変わったら errWriting。
func copyIn(folder, p string, st store.Stamp, workdir string) error {
	src, err := os.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer src.Close()
	in, err := src.Open(p)
	if err != nil {
		return err
	}
	defer in.Close()
	unchanged := func() error {
		info, err := in.Stat()
		if err == nil && stampOf(info) != st {
			err = errWriting
		}
		return err
	}
	if err := unchanged(); err != nil {
		return err
	}
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		return err
	}
	dst, err := os.OpenRoot(workdir)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := op.CopyIn(dst, p, in); err != nil {
		return err
	}
	return unchanged()
}

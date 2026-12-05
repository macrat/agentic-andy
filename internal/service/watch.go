package service

import (
	"context"
	"errors"
	"io"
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
	s     *Service
	task  string
	watch *scenario.Watch
	args  map[string]any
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
	w := &watcher{s: s, task: name, watch: t.Watch, args: t.Args, reported: map[string]string{}}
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
		case <-time.After(w.s.watchInterval):
		}
		w.poll(ctx)
	}
}

func (w *watcher) poll(ctx context.Context) {
	now, err := stamp(w.watch)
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
		if ctx.Err() != nil {
			return
		}
		if !w.report(p, w.s.startWatched(ctx, w.task, w.watch, w.args, p, st)) {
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
		w.s.log.Warn("見張るファイルで起動できません", "task", w.task, "folder", w.watch.Folder, "path", key, "error", err)
	}
	return true
}

// startWatched は、見張るファイルを作業フォルダに写してタスクを動かし始める。
func (s *Service) startWatched(ctx context.Context, name string, w *scenario.Watch, args map[string]any, p string, st store.Stamp) error {
	params := maps.Clone(args)
	params[w.Param] = p
	_, err := s.start(ctx, name, params,
		func(r store.Run) error { return copyIn(w.Folder, p, st, s.workdir(r)) },
		func(ctx context.Context, r store.Run) error { return s.store.CreateWatchedRun(ctx, r, p, st) })
	return err
}

// copyIn はフォルダ folder のファイル p を、作業フォルダ workdir の同じパスに写す。写す前か間にファイルが変わったら errWriting。
func copyIn(folder, p string, st store.Stamp, workdir string) (err error) {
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
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		return err
	}
	dst, err := os.OpenRoot(workdir)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := op.MkdirParent(dst, p); err != nil {
		return err
	}
	out, err := dst.Create(p)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if stampOf(info) != st {
		return errWriting
	}
	return nil
}

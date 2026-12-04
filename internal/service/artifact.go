package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/macrat/agentic-andy/internal/store"
)

// Artifact はアーティファクト。Expires は今の保持期間の設定で消える時刻。
type Artifact struct {
	Run     string    `json:"run"`
	Task    string    `json:"task"`
	Name    string    `json:"name"`
	Size    int64     `json:"size"`
	Created time.Time `json:"createdAt"`
	Expires time.Time `json:"expiresAt"`
}

// ArtifactFilter はアーティファクトの一覧の絞り込み。
type ArtifactFilter = store.ArtifactFilter

// artifactDir は実行のアーティファクトを置くフォルダ。
func (s *Service) artifactDir(run string) string { return filepath.Join(s.dir, "artifacts", run) }

// runArtifacts は 1 つの実行のアーティファクトの保存先。
type runArtifacts struct {
	s         *Service
	run, task string
}

// Save は、同じフォルダの一時ファイルに書いてから置き換えるので、途中で止まっても半端なものを残さない。
func (a runArtifacts) Save(ctx context.Context, name string, content io.Reader) error {
	dir := a.s.artifactDir(a.run)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := ".tmp-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	size, err := io.Copy(f, content)
	if err = errors.Join(err, f.Close()); err == nil {
		// 名前がフォルダの外を指していれば、ここで失敗する
		err = root.Rename(tmp, name)
	}
	if err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return a.s.store.PutArtifact(ctx, store.Artifact{Run: a.run, Task: a.task, Name: name, Size: size})
}

// Artifacts はアーティファクトを新しい順に返す。
func (s *Service) Artifacts(ctx context.Context, f ArtifactFilter) ([]Artifact, error) {
	settings, err := s.store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	days := artifactRetention.Days(settings)
	list, err := s.store.Artifacts(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]Artifact, len(list))
	for i, a := range list {
		out[i] = Artifact{Run: a.Run, Task: a.Task, Name: a.Name, Size: a.Size, Created: a.Created, Expires: a.Created.AddDate(0, 0, days)}
	}
	return out, nil
}

// OpenArtifact はアーティファクトの中身を開く。閉じるのは呼んだ側。
func (s *Service) OpenArtifact(ctx context.Context, run, name string) (*os.File, store.Artifact, error) {
	list, err := s.store.Artifacts(ctx, ArtifactFilter{Run: run, Name: name})
	if err != nil {
		return nil, store.Artifact{}, err
	}
	if len(list) == 0 {
		return nil, store.Artifact{}, fmt.Errorf("アーティファクト %s が%w", name, ErrNotFound)
	}
	root, err := os.OpenRoot(s.artifactDir(run))
	if err != nil {
		return nil, store.Artifact{}, err
	}
	defer root.Close()
	f, err := root.Open(name)
	return f, list[0], err
}

// DeleteArtifact はアーティファクトを消す。
func (s *Service) DeleteArtifact(ctx context.Context, run, name string) error {
	if err := s.store.DeleteArtifact(ctx, run, name); err != nil {
		return fmt.Errorf("アーティファクト %s が%w", name, err)
	}
	root, err := os.OpenRoot(s.artifactDir(run))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	err = root.Remove(name)
	root.Close()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// 実行のアーティファクトがなくなればフォルダも消す。まだあれば消えない
	_ = os.Remove(s.artifactDir(run))
	return nil
}

// tidyArtifacts は、目録にない(書きかけで止まったなどの)アーティファクトのファイルを消す。
func (s *Service) tidyArtifacts(ctx context.Context) error {
	runs, err := os.ReadDir(filepath.Join(s.dir, "artifacts"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	all, err := s.store.Artifacts(ctx, ArtifactFilter{})
	if err != nil {
		return err
	}
	known := map[string]map[string]bool{}
	for _, a := range all {
		if known[a.Run] == nil {
			known[a.Run] = map[string]bool{}
		}
		known[a.Run][a.Name] = true
	}
	var errs []error
	for _, run := range runs {
		dir := filepath.Join(s.dir, "artifacts", run.Name())
		if known[run.Name()] == nil {
			errs = append(errs, os.RemoveAll(dir))
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, f := range files {
			if !known[run.Name()][f.Name()] {
				errs = append(errs, os.RemoveAll(filepath.Join(dir, f.Name())))
			}
		}
	}
	return errors.Join(errs...)
}

package service

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/store"
)

// Artifact はアーティファクト。Run は作った実行の ID で、タスクに渡したものは upload-、チャットに添えたものは chat- で始まる。
// Expires は今の保持期間の設定で消える時刻。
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

// Find は、同じタスクのアーティファクトのうち、名前が pattern に合うものの名前を順に返す。
func (a runArtifacts) Find(ctx context.Context, pattern string) ([]string, error) {
	list, err := a.s.store.Artifacts(ctx, ArtifactFilter{Task: a.task})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, x := range list {
		if ok, err := path.Match(pattern, x.Name); err != nil {
			return nil, err
		} else if ok {
			seen[x.Name] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// Open は、同じタスクの name のアーティファクトのうち、いちばん新しいものを開く。
func (a runArtifacts) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	list, err := a.s.store.Artifacts(ctx, ArtifactFilter{Task: a.task, Name: name})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("アーティファクト %s が%w", name, ErrNotFound)
	}
	f, _, err := a.s.OpenArtifact(ctx, list[0].Run, name)
	return f, err
}

// PutArtifact は、外から渡すファイル(チャットに添えたテンプレートなど)をタスクのアーティファクトとして置く。
// シナリオは artifact.load で読み出す。タスクを登録する前に置いてもよい。実行の ID の代わりに upload- で始まる ID を付ける。
func (s *Service) PutArtifact(ctx context.Context, task, name string, content io.Reader) (Artifact, error) {
	return s.putArtifact(ctx, "upload-", task, name, content)
}

// SaveAttachment は、チャットに添えたファイルを、どのタスクにも属さないアーティファクトとして置く。
// 実行の ID の代わりに chat- で始まる ID を付ける。保持期間が過ぎれば、ほかのアーティファクトと同じく消える。
func (s *Service) SaveAttachment(ctx context.Context, name string, content io.Reader) (Artifact, error) {
	return s.putArtifact(ctx, "chat-", "", name, content)
}

// CheckArtifactName は、アーティファクトの名前がフォルダを含まない 1 つのファイルの名前かを確かめる。
func CheckArtifactName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return errors.New("アーティファクトの名前にフォルダは含められません: " + name)
	}
	return nil
}

func (s *Service) putArtifact(ctx context.Context, prefix, task, name string, content io.Reader) (Artifact, error) {
	if err := CheckArtifactName(name); err != nil {
		return Artifact{}, diag.List{{Path: "/name", Message: err.Error()}}
	}
	run := prefix + rand.Text()
	if err := (runArtifacts{s: s, run: run, task: task}).Save(ctx, name, content); err != nil {
		return Artifact{}, err
	}
	list, err := s.Artifacts(ctx, ArtifactFilter{Run: run})
	if err != nil {
		return Artifact{}, err
	}
	return list[0], nil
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

// deleteArtifact はアーティファクトを消す。
func (s *Service) deleteArtifact(ctx context.Context, run, name string) error {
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

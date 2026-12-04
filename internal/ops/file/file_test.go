package file

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/macrat/agentic-andy/internal/op"
)

type files struct {
	t   *testing.T
	env *op.Env
}

func newFiles(t *testing.T) *files {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &files{t: t, env: &op.Env{Workdir: root}}
}

func (f *files) call(name string, args map[string]any) (any, error) {
	f.t.Helper()
	for _, s := range Family.Specs {
		if s.Name == name {
			return s.Run(context.Background(), &op.Call{Args: args, Env: f.env})
		}
	}
	f.t.Fatalf("no op %s", name)
	return nil, nil
}

func TestReadWrite(t *testing.T) {
	t.Parallel()
	f := newFiles(t)
	if _, err := f.call("file.write", map[string]any{"path": "a/b.csv", "content": "\xef\xbb\xbfname,n\nx,1\ny,2\n"}); err != nil {
		t.Fatal(err)
	}
	got, err := f.call("file.read", map[string]any{"path": "a/b.csv", "format": "csv"})
	want := []any{map[string]any{"name": "x", "n": "1"}, map[string]any{"name": "y", "n": "2"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("csv = %v, %v", got, err)
	}
	f.call("file.write", map[string]any{"path": "j.json", "content": map[string]any{"k": []any{1.0}}})
	f.call("file.write", map[string]any{"path": "j.json", "content": "", "append": true})
	if got, _ := f.call("file.read", map[string]any{"path": "j.json", "format": "json"}); !reflect.DeepEqual(got, map[string]any{"k": []any{1.0}}) {
		t.Errorf("json = %v", got)
	}
	if got, _ := f.call("file.list", map[string]any{"pattern": "**/*.csv"}); !reflect.DeepEqual(got, []any{"a/b.csv"}) {
		t.Errorf("list = %v", got)
	}
	if got, _ := f.call("file.exists", map[string]any{"path": "nope"}); got != false {
		t.Errorf("exists = %v", got)
	}
}

func TestStaysInside(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	f := newFiles(t)
	if err := os.Symlink(outside, filepath.Join(f.env.Workdir.Name(), "link")); err != nil {
		t.Skip("symlink:", err)
	}
	for _, p := range []string{"../secret", "link/secret", filepath.Join(outside, "secret")} {
		if _, err := f.call("file.read", map[string]any{"path": p}); err == nil {
			t.Errorf("%s: read outside", p)
		}
		if _, err := f.call("file.write", map[string]any{"path": p, "content": "y"}); err == nil {
			t.Errorf("%s: wrote outside", p)
		}
	}
	if _, err := f.call("file.list", map[string]any{"pattern": "../*"}); err == nil {
		t.Error("listed outside")
	}
}

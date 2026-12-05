package artifact

import (
	"bytes"
	"context"
	"io"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/scenario"
)

type saved map[string]string

func (s saved) Save(_ context.Context, name string, content io.Reader) error {
	var b bytes.Buffer
	if _, err := io.Copy(&b, content); err != nil {
		return err
	}
	s[name] = b.String()
	return nil
}

func (s saved) Find(_ context.Context, pattern string) ([]string, error) {
	var out []string
	for name := range s {
		if ok, _ := path.Match(pattern, name); ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s saved) Open(_ context.Context, name string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(s[name])), nil
}

func TestSave(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.MkdirAll("out", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("out/a.txt", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := saved{}
	env := &op.Env{Workdir: root, Artifacts: store}
	for args, want := range map[string]map[string]any{
		"a.txt": {"path": "out/a.txt"},
		"b.txt": {"path": "out/a.txt", "name": "b.txt"},
	} {
		got, err := Family.Specs[0].Run(context.Background(), &op.Call{Args: want, Env: env})
		if err != nil || got != args || store[args] != "x" {
			t.Errorf("%v: %v, %v, %v", want, got, err, store)
		}
	}
	if _, err := Family.Specs[0].Run(context.Background(), &op.Call{Args: map[string]any{"path": "../x"}, Env: env}); err == nil {
		t.Error("作業フォルダの外を読めました")
	}

	got, err := Family.Specs[1].Run(context.Background(), &op.Call{Args: map[string]any{"pattern": "*.txt", "dir": "in"}, Env: env})
	if err != nil || !reflect.DeepEqual(got, []any{"in/a.txt", "in/b.txt"}) {
		t.Fatalf("load = %v, %v", got, err)
	}
	if b, err := root.ReadFile("in/b.txt"); err != nil || string(b) != "x" {
		t.Errorf("in/b.txt = %q, %v", b, err)
	}
	if got, err := Family.Specs[1].Run(context.Background(), &op.Call{Args: map[string]any{"pattern": "none"}, Env: env}); err != nil || !reflect.DeepEqual(got, []any{}) {
		t.Errorf("load none = %v, %v", got, err)
	}
}

// TestFlows は、承認画面の送り先にアーティファクトの名前が出ることを確かめる。
func TestFlows(t *testing.T) {
	t.Parallel()
	s, err := scenario.Load([]byte(`{"params":{"p":{"type":"string"}},"steps":[
		{"id":"a","op":"artifact.save","args":{"path":{"$ref":"p"},"name":"report.csv"}},
		{"id":"b","op":"artifact.save","args":{"path":"out/x.pdf"}},
		{"id":"c","op":"artifact.save","args":{"path":{"$ref":"p"}}},
		{"id":"d","op":"artifact.save","args":{"path":"x","name":"../x"}}
	]}`), op.NewCatalog(Family))
	if err == nil {
		t.Fatal("フォルダを含む名前を受け付けました")
	}
	s, err = scenario.Load([]byte(`{"params":{"p":{"type":"string"}},"steps":[
		{"id":"a","op":"artifact.save","args":{"path":{"$ref":"p"},"name":"report.csv"}},
		{"id":"b","op":"artifact.save","args":{"path":"out/x.pdf"}},
		{"id":"c","op":"artifact.save","args":{"path":{"$ref":"p"}}}
	]}`), op.NewCatalog(Family))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range scenario.Flows(s, nil) {
		got = append(got, f.To)
	}
	want := []string{"artifact.save:report.csv", "artifact.save:x.pdf", "artifact.save"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("flows = %v, want %v", got, want)
	}
}

package pdf_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/ops/pdf"
	"github.com/macrat/agentic-andy/internal/testutil"
)

func TestTextAndImages(t *testing.T) {
	cat := engine.Catalog{}.Add(core.Ops()...).Add(pdf.Ops()...)
	s := testutil.Parse(t, `{"steps": [
		{"id": "t", "op": "pdf.text", "args": {"path": "in/doc.pdf"}, "as": "pages"},
		{"id": "i", "op": "pdf.images", "args": {"path": "in/doc.pdf", "dpi": 50}, "as": "imgs"}
	], "output": "{pages: $pages, imgs: $imgs}"}`)
	m, _ := testutil.Machine(t, s, cat, testutil.NewServices())
	os.MkdirAll(filepath.Join(m.Env.WorkDir, "in"), 0o700)
	os.WriteFile(filepath.Join(m.Env.WorkDir, "in/doc.pdf"), testutil.PDF("Hello page one", "Second page"), 0o600)
	out := m.Run(context.Background())
	if out.Status != engine.Succeeded {
		t.Fatalf("%+v", out)
	}
	o := out.Output.(map[string]any)
	pages := o["pages"].([]any)
	if len(pages) != 2 || !strings.Contains(pages[0].(string), "Hello page one") || !strings.Contains(pages[1].(string), "Second page") {
		t.Fatalf("%#v", pages)
	}
	if !reflect.DeepEqual(o["imgs"], []any{"pdf-images/doc/1.png", "pdf-images/doc/2.png"}) {
		t.Fatalf("%#v", o["imgs"])
	}
	png, err := os.ReadFile(filepath.Join(m.Env.WorkDir, "pdf-images/doc/1.png"))
	if err != nil || !strings.HasPrefix(string(png), "\x89PNG") {
		t.Fatalf("PNG ではありません: %v", err)
	}
}

// Package pdf は、作業フォルダの PDF からテキストを抜き出し、ページを画像にする操作。
//
// PDFium を WebAssembly で動かすので、cgo も外部のプログラムも要らない。
package pdf

import (
	"bytes"
	"context"
	"fmt"
	"image/png"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/references"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"

	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/ops/core"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

// Ops は PDF の操作。
func Ops() []*engine.Op { return []*engine.Op{text, images} }

var (
	poolOnce sync.Once
	pool     pdfium.Pool
	poolErr  error
)

// instance は PDFium を 1 つ借りる。最初の呼び出しで WebAssembly をコンパイルする(数秒かかる)。
func instance(ctx context.Context) (pdfium.Pdfium, error) {
	poolOnce.Do(func() {
		// FSConfig を空にして、ホストのファイルシステムを WebAssembly に見せない。データはバイト列で渡す。
		pool, poolErr = webassembly.Init(webassembly.Config{MinIdle: 0, MaxIdle: 1, MaxTotal: 4, FSConfig: wazero.NewFSConfig()})
	})
	if poolErr != nil {
		return nil, fmt.Errorf("PDF を読む部品を準備できません: %w", poolErr)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	return pool.GetInstanceWithContext(ctx)
}

// open は作業フォルダの PDF を開き、fn に渡す。
func open(ctx context.Context, c *engine.Call, args map[string]any, fn func(p pdfium.Pdfium, doc references.FPDF_DOCUMENT, pages int) error) error {
	p, err := engine.ArgString(args, "path")
	if err != nil {
		return err
	}
	if p, err = core.CleanPath(p); err != nil {
		return err
	}
	data, err := core.ReadWork(c, p)
	if err != nil {
		return err
	}
	inst, err := instance(ctx)
	if err != nil {
		return err
	}
	defer inst.Close()
	doc, err := inst.OpenDocument(&requests.OpenDocument{File: &data})
	if err != nil {
		return fmt.Errorf("PDF %s を開けません: %w", p, err)
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	count, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil {
		return err
	}
	return fn(inst, doc.Document, count.PageCount)
}

func page(doc references.FPDF_DOCUMENT, i int) requests.Page {
	return requests.Page{ByIndex: &requests.PageByIndex{Document: doc, Index: i}}
}

var pathArg = ArgSpec{Name: "path", Type: TString, Required: true, Doc: "PDF のパス(作業フォルダの中の相対パス)"}

var text = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "pdf.text",
		Summary: "PDF のテキストを、ページごとの文字列の配列で返す",
		Args:    []ArgSpec{pathArg},
		Output:  TArray(TString),
		Analyze: func(c *OpCheck) *Type {
			c.From(c.Pool(PoolFile)...)
			c.From(c.Arg("path").Sources...)
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		out := []any{}
		err := open(ctx, c, args, func(p pdfium.Pdfium, doc references.FPDF_DOCUMENT, pages int) error {
			for i := 0; i < pages; i++ {
				t, err := p.GetPageText(&requests.GetPageText{Page: page(doc, i)})
				if err != nil {
					return err
				}
				out = append(out, strings.ReplaceAll(t.Text, "\r\n", "\n"))
			}
			return nil
		})
		return out, err
	},
}

var images = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "pdf.images",
		Summary: "PDF の各ページを PNG にして作業フォルダに保存し、パスの配列を返す。llm.chat の images に渡せる",
		Doc:     "dpi は解像度(既定 100)。dir は保存先のフォルダ(既定 pdf-images/<PDF の名前>)。",
		Args:    []ArgSpec{pathArg, {Name: "dpi", Type: TNumber}, {Name: "dir", Type: TString}},
		Output:  TArray(TString),
		Analyze: func(c *OpCheck) *Type {
			c.AddPool(PoolFile, c.Args("path", "dpi", "dir").Sources)
			c.From(c.Pool(PoolFile)...) // パスの数は PDF のページの数
			c.From(c.Args("path", "dir").Sources...)
			return nil
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		dpi, err := engine.ArgNumber(args, "dpi", 100)
		if err != nil {
			return nil, err
		}
		if dpi < 10 || dpi > 600 {
			return nil, fmt.Errorf("dpi は 10 から 600 の間にしてください")
		}
		src, _ := engine.ArgString(args, "path")
		if src, err = core.CleanPath(src); err != nil {
			return nil, err
		}
		dir, _ := engine.ArgString(args, "dir")
		if dir == "" {
			dir = "pdf-images/" + strings.TrimSuffix(path.Base(src), path.Ext(src))
		}
		if dir, err = core.CleanPath(dir); err != nil {
			return nil, err
		}
		// 保存先を作れないなら、描く前に断る。
		root, err := core.OpenWork(c)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		out := []any{}
		err = open(ctx, c, args, func(p pdfium.Pdfium, doc references.FPDF_DOCUMENT, pages int) error {
			for i := 0; i < pages; i++ {
				r, err := p.RenderPageInDPI(&requests.RenderPageInDPI{Page: page(doc, i), DPI: int(dpi)})
				if err != nil {
					return err
				}
				var buf bytes.Buffer
				err = png.Encode(&buf, r.Result.RenderedImage)
				r.Cleanup()
				if err != nil {
					return err
				}
				name := fmt.Sprintf("%s/%d.png", dir, i+1)
				if err := root.WriteFile(name, buf.Bytes(), 0o600); err != nil {
					return err
				}
				out = append(out, name)
			}
			return nil
		})
		return out, err
	},
}

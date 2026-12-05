// Package pdf は作業フォルダの PDF を読む操作。
//
// PDF は PDFium(Chrome の PDF エンジン)を WebAssembly にしたもので読む。
// cgo なしで実行ファイルに入り、壊れた PDF や悪意のある PDF もサンドボックスの中で扱える。
// フォントを埋め込まない日本語の PDF(UniJIS-UCS2-H などの定義済み CMap)も読める。
package pdf

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/klippa-app/go-pdfium"
	"github.com/klippa-app/go-pdfium/requests"
	"github.com/klippa-app/go-pdfium/webassembly"
	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"

	"github.com/macrat/agentic-andy/internal/op"
)

// Family は PDF の操作。
var Family = op.Family{
	Specs: []*op.Spec{
		{
			Name:      "pdf.text",
			Traceless: true,
			Output:    "ページごとの文字列の配列。画像だけのページは空になる",
			Args:      []*op.Arg{{Name: "path", Schema: op.NonEmptyString, Description: "作業フォルダからのパス"}},
			Run:       text,
		},
	},
}

func text(ctx context.Context, c *op.Call) (any, error) {
	f, err := c.Env.Workdir.Open(c.String("path"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return extract(ctx, f, info.Size())
}

// extract は PDF のページごとの文字列を返す。改行は \n にそろえる。
// PDFium は必要な部分だけを r から読むので、大きな PDF も丸ごとメモリには載せない。
func extract(ctx context.Context, r io.ReadSeeker, size int64) ([]any, error) {
	pool, err := getPool()
	if err != nil {
		return nil, err
	}
	inst, err := pool.GetInstanceWithContext(ctx)
	if err != nil {
		return nil, err
	}
	defer inst.Close()
	doc, err := inst.OpenDocument(&requests.OpenDocument{FileReader: r, FileReaderSize: size})
	if err != nil {
		return nil, err
	}
	defer inst.FPDF_CloseDocument(&requests.FPDF_CloseDocument{Document: doc.Document})
	count, err := inst.FPDF_GetPageCount(&requests.FPDF_GetPageCount{Document: doc.Document})
	if err != nil {
		return nil, err
	}
	pages := make([]any, count.PageCount)
	for i := range pages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := requests.Page{ByIndex: &requests.PageByIndex{Document: doc.Document, Index: i}}
		if pages[i], err = pageText(inst, page); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

func pageText(inst pdfium.Pdfium, page requests.Page) (string, error) {
	tp, err := inst.FPDFText_LoadPage(&requests.FPDFText_LoadPage{Page: page})
	if err != nil {
		return "", err
	}
	defer inst.FPDFText_ClosePage(&requests.FPDFText_ClosePage{TextPage: tp.TextPage})
	n, err := inst.FPDFText_CountChars(&requests.FPDFText_CountChars{TextPage: tp.TextPage})
	if err != nil {
		return "", err
	}
	res, err := inst.FPDFText_GetText(&requests.FPDFText_GetText{TextPage: tp.TextPage, Count: n.Count})
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(res.Text, "\r\n", "\n"), nil
}

// getPool は PDFium の実行環境を初めて使うときに作る。
// WebAssembly の機械語への変換に数秒かかるので、変換結果を OS のキャッシュフォルダに置いて次から使う。
var getPool = sync.OnceValues(func() (pdfium.Pool, error) {
	rc := wazero.NewRuntimeConfig().WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling)
	if dir, err := os.UserCacheDir(); err == nil {
		if cache, err := wazero.NewCompilationCacheWithDir(filepath.Join(dir, "agentic-andy", "wazero")); err == nil {
			rc = rc.WithCompilationCache(cache)
		}
	}
	pool, err := webassembly.Init(webassembly.Config{
		MaxTotal: runtime.NumCPU(),
		// 既定ではホストのファイルシステム全体が見えるので、何も見せない。PDF はメモリで渡す。
		FSConfig:      wazero.NewFSConfig(),
		RuntimeConfig: rc,
		Stdout:        io.Discard,
		Stderr:        io.Discard,
	})
	if err != nil {
		return nil, fmt.Errorf("PDFium を起動できません: %w", err)
	}
	return pool, nil
})

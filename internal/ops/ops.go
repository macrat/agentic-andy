// Package ops はシナリオで使えるすべての操作をまとめる。
package ops

import (
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/ops/file"
	"github.com/macrat/agentic-andy/internal/ops/llm"
	"github.com/macrat/agentic-andy/internal/ops/mcp"
	"github.com/macrat/agentic-andy/internal/ops/pdf"
)

// Catalog はすべての操作。
var Catalog = op.NewCatalog(file.Family, pdf.Family, browser.Family, llm.Family, mcp.Family)

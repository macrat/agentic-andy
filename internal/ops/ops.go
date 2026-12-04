// Package ops はシナリオで使えるすべての操作をまとめる。
package ops

import (
	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/ops/artifact"
	"github.com/macrat/agentic-andy/internal/ops/browser"
	"github.com/macrat/agentic-andy/internal/ops/file"
	"github.com/macrat/agentic-andy/internal/ops/kv"
	"github.com/macrat/agentic-andy/internal/ops/llm"
	"github.com/macrat/agentic-andy/internal/ops/mcp"
	"github.com/macrat/agentic-andy/internal/ops/pdf"
)

// Families はすべての操作の種類。
var Families = []op.Family{file.Family, artifact.Family, kv.Family, pdf.Family, browser.Family, llm.Family, mcp.Family}

// Catalog はすべての操作。
var Catalog = op.NewCatalog(Families...)

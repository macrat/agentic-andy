// Package mcp はシナリオで定義した MCP サーバーのツールを呼ぶ操作。
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/engine"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

const (
	// connectTimeout は接続して最初のやりとりを終えるまで待つ時間。
	connectTimeout = time.Minute
	// callTimeout はツール 1 回の呼び出しを待つ時間。
	callTimeout = 5 * time.Minute
)

// Ops は MCP の操作。
func Ops() []*engine.Op {
	return []*engine.Op{call, tools}
}

// checkServer は server の引数が、シナリオに書いた MCP サーバーかを確かめる。
func checkServer(c *OpCheck) (string, bool) {
	name, _ := c.LitString("server")
	s := c.MCP(name)
	if s == nil {
		c.Errorf("MCP サーバー %q はシナリオの mcp に書かれていません", name)
		return name, false
	}
	if s.URL != "" && s.Secret != "" {
		if origin, err := OriginOf(s.URL); err == nil {
			c.Secret(origin, s.Secret)
		}
	}
	return name, true
}

var toolInfoType = TArray(TObject(map[string]*Type{"name": TString, "description": TString, "inputSchema": TUnknown, "outputSchema": TUnknown}))

var tools = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "mcp.tools",
		Summary: "MCP サーバーのツールの一覧(名前・説明・引数と結果の JSON Schema)を読む",
		Doc:     `server はシナリオの "mcp" に書いたサーバーの名前。`,
		Args: []ArgSpec{
			{Name: "server", Type: TString, Required: true, Literal: true, Doc: `シナリオの "mcp" に書いたサーバーの名前`},
		},
		Output: toolInfoType,
		Analyze: func(c *OpCheck) *Type {
			name, ok := checkServer(c)
			if ok {
				c.Send(DestMCP(name))
				c.Read(SrcMCP(name), toolInfoType)
			}
			return toolInfoType
		},
	},
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		server, err := engine.ArgString(args, "server")
		if err != nil {
			return nil, err
		}
		list, err := ListTools(ctx, c, server)
		if err != nil {
			return nil, err
		}
		return plain(list)
	},
}

var call = &engine.Op{
	OpSpec: &OpSpec{
		Name:      "mcp.call",
		Summary:   "MCP サーバーのツールを呼ぶ",
		Output:    TUnknown,
		OutputDoc: "schema があればその形の値。なければ、ツールが返した構造のある値か、文字列",
		Doc: `server はシナリオの "mcp" に書いたサーバーの名前。tool はツールの名前、arguments はツールに渡す引数のオブジェクト。` +
			"結果は、ツールが構造のある値を返せばその値、なければ文字列。ツールがエラーを返すと失敗する。" +
			"schema に結果の JSON Schema を書くと、結果をその型として扱い、合わなければ失敗する(文字列の結果がそのままでは合わなければ、JSON として読む)。" +
			"ツールが outputSchema を持っていれば、mcp.tools の outputSchema をそのまま書ける。",
		Args: []ArgSpec{
			{Name: "server", Type: TString, Required: true, Literal: true, Doc: `シナリオの "mcp" に書いたサーバーの名前`},
			{Name: "tool", Type: TString, Required: true, Literal: true, Doc: "ツールの名前"},
			{Name: "arguments", Type: TMap(TUnknown), Doc: "ツールに渡す引数"},
			{Name: "schema", Type: TMap(TUnknown), Literal: true, Doc: "結果の JSON Schema"},
		},
		Analyze: func(c *OpCheck) *Type {
			out := TUnknown
			if raw, ok := c.Lit("schema").(map[string]any); ok {
				if _, err := resolveSchema(raw); err != nil {
					c.Errorf("schema を読めません: %v", err)
				} else {
					out = FromSchema(raw)
				}
			}
			name, ok := checkServer(c)
			if !ok {
				return out
			}
			c.Send(DestMCP(name), c.Args("tool", "arguments"))
			c.Read(SrcMCP(name), out)
			return out
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		server, err := engine.ArgString(args, "server")
		if err != nil {
			return nil, err
		}
		tool, err := engine.ArgString(args, "tool")
		if err != nil {
			return nil, err
		}
		if tool == "" {
			return nil, errors.New("tool が空です")
		}
		arguments, ok := args["arguments"].(map[string]any)
		if !ok && args["arguments"] != nil {
			return nil, fmt.Errorf("引数 arguments はオブジェクトでなければなりません(%s)", TypeOf(args["arguments"]))
		}
		if arguments == nil {
			arguments = map[string]any{}
		}
		cs, err := session(ctx, c, server)
		if err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		res, err := cs.CallTool(cctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
		// 返事がなくても、相手に届いているかもしれないので送ったものとして残す。
		c.Sent(DestMCP(server), "ツール "+tool+" を呼び出しました")
		if err != nil {
			return nil, dropIfBroken(c, server, fmt.Errorf("MCP サーバー %s のツール %s を呼べませんでした: %w", server, tool, err))
		}
		v, err := result(res)
		if err != nil {
			return nil, err
		}
		if raw, ok := args["schema"].(map[string]any); ok {
			out, err := conform(v, raw)
			if err != nil {
				// 送ったあとなので再開ではやり直さない。受け取った結果を記録に残し、直すときに使えるようにする。
				c.Log("schema に合わなかったツールの結果", v)
			}
			return out, err
		}
		return v, nil
	},
}

// resolveSchema は JSON Schema を、値を確かめられる形にする。
func resolveSchema(raw map[string]any) (*jsonschema.Resolved, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return s.Resolve(nil)
}

// conform は、ツールの結果が schema に合うかを確かめる。文字列の結果がそのままでは合わなければ、JSON として読んで確かめる。
func conform(v any, raw map[string]any) (any, error) {
	rs, err := resolveSchema(raw)
	if err != nil {
		return nil, fmt.Errorf("schema を読めません: %w", err)
	}
	if text, ok := v.(string); ok && rs.Validate(text) != nil {
		var parsed any
		if json.Unmarshal([]byte(text), &parsed) == nil {
			v = parsed
		}
	}
	if err := rs.Validate(v); err != nil {
		return nil, fmt.Errorf("ツールの結果が schema に合いません: %w", err)
	}
	return v, nil
}

// result はツールの結果をシナリオの値にする。
func result(res *mcp.CallToolResult) (any, error) {
	var texts []string
	for _, ct := range res.Content {
		if t, ok := ct.(*mcp.TextContent); ok {
			texts = append(texts, t.Text)
		}
	}
	text := strings.Join(texts, "\n")
	if res.IsError {
		if text == "" {
			text = "理由は書かれていません"
		}
		return nil, fmt.Errorf("ツールが失敗しました: %s", text)
	}
	if res.StructuredContent != nil {
		return plain(res.StructuredContent)
	}
	return text, nil
}

// plain は値を JSON にしてから読み直し、シナリオで扱う形(数は float64 など)にそろえる。
func plain(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("ツールの結果を読めません: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("ツールの結果を読めません: %w", err)
	}
	return out, nil
}

// ToolInfo は MCP サーバーのツールの説明。
type ToolInfo struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	InputSchema  any    `json:"inputSchema"`
	OutputSchema any    `json:"outputSchema,omitempty"`
}

// ListTools は MCP サーバーのツールの一覧を返す。接続は mcp.call と同じものを使う。
func ListTools(ctx context.Context, c *engine.Call, server string) ([]ToolInfo, error) {
	cs, err := session(ctx, c, server)
	if err != nil {
		return nil, err
	}
	c.Shared(DestMCP(server), "MCP サーバー "+server+" のツールの一覧を読みました")
	lctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	tools := []ToolInfo{}
	for t, err := range cs.Tools(lctx, nil) {
		if err != nil {
			return nil, dropIfBroken(c, server, fmt.Errorf("MCP サーバー %s のツールの一覧を読めませんでした: %w", server, err))
		}
		schema, err := plain(t.InputSchema)
		if err != nil {
			return nil, err
		}
		info := ToolInfo{Name: t.Name, Description: t.Description, InputSchema: schema}
		if t.OutputSchema != nil {
			if info.OutputSchema, err = plain(t.OutputSchema); err != nil {
				return nil, err
			}
		}
		tools = append(tools, info)
	}
	return tools, nil
}

func resourceKey(server string) string { return "mcp:" + server }

// dropIfBroken は、接続が切れていたら閉じて、次の呼び出しで開き直させる。閉じたときにわかったこと
// (stdio のサーバーが終わったときの状態など。切れた原因の手がかりになる)を err につないで返す。
func dropIfBroken(c *engine.Call, server string, err error) error {
	if errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing) {
		if cerr := c.Env.DropResource(resourceKey(server)); cerr != nil && !errors.Is(cerr, mcp.ErrConnectionClosed) {
			return errors.Join(err, fmt.Errorf("MCP サーバー %s を閉じたとき: %w", server, cerr))
		}
	}
	return err
}

// session は MCP サーバーとの接続を返す。1 つの実行の間は同じ接続を使い、実行の終わりに閉じる。
func session(ctx context.Context, c *engine.Call, server string) (*mcp.ClientSession, error) {
	if c.Scenario == nil || c.Scenario.MCP[server] == nil {
		return nil, fmt.Errorf("MCP サーバー %q はシナリオの mcp に書かれていません", server)
	}
	s := c.Scenario.MCP[server]
	r, err := c.Env.Resource(resourceKey(server), func() (io.Closer, error) {
		t, err := transport(c, s)
		if err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, connectTimeout)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "agentic-andy", Version: "1"}, nil)
		cs, err := client.Connect(cctx, t, nil)
		if err != nil {
			return nil, err
		}
		return cs, nil
	})
	if err != nil {
		return nil, fmt.Errorf("MCP サーバー %s に接続できませんでした: %w", server, err)
	}
	return r.(*mcp.ClientSession), nil
}

func transport(c *engine.Call, s *MCPServer) (mcp.Transport, error) {
	switch {
	case len(s.Command) > 0 && s.URL == "":
		cmd := exec.Command(s.Command[0], s.Command[1:]...)
		cmd.Dir = c.Env.WorkDir
		return &mcp.CommandTransport{Command: cmd}, nil
	case s.URL != "" && len(s.Command) == 0:
		origin, err := OriginOf(s.URL)
		if err != nil {
			return nil, err
		}
		var rt http.RoundTripper = http.DefaultTransport
		if s.Secret != "" {
			token, err := c.Env.Services.Secret(origin, s.Secret)
			if err != nil {
				return nil, err
			}
			rt = &bearer{origin: origin, token: token, next: rt}
		}
		hc := &http.Client{
			Transport: rt,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if o, err := OriginOf(req.URL.String()); err != nil || o != origin {
					return fmt.Errorf("別のオリジン %s への転送には従いません", req.URL.Redacted())
				}
				if len(via) >= 10 {
					return errors.New("転送が多すぎます")
				}
				return nil
			},
		}
		return &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: hc}, nil
	}
	return nil, errors.New("MCP サーバーには command か url のどちらか一方を書いてください")
}

// bearer は、サーバーと同じオリジンへのリクエストにだけ Authorization: Bearer を付ける。
type bearer struct {
	origin string
	token  string
	next   http.RoundTripper
}

func (b *bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if o, err := OriginOf(req.URL.String()); err == nil && o == b.origin {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(req)
}

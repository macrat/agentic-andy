// Package mcp は、設定した MCP サーバーのツールを呼ぶ操作。
//
// サーバーは 1 回の実行の中で、初めて使うときにつなぎ、実行の終わりまで使い回す。
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/origin"
)

var valuesSchema = map[string]any{"type": "object", "additionalProperties": op.ValueSchema}

func urlSchema(description string) map[string]any {
	return map[string]any{"type": "string", "pattern": "^https?://[^/]", "description": description}
}

// Family は MCP の操作。
var Family = op.Family{
	Section: "mcp",
	// 設定は、サーバーの名前ごとに、起動するコマンドか、つなぐ URL(Streamable HTTP)。
	SettingsSchema: map[string]any{
		"type": "object",
		// 名前は送り先 `mcp:サーバー/ツール` に入るので / を含めない。
		"propertyNames": map[string]any{"pattern": "^[^/]+$"},
		"additionalProperties": map[string]any{
			"oneOf": []any{
				map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"command"},
					"properties": map[string]any{
						"command": op.NonEmptyString,
						"args":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"env":     valuesSchema,
						"origin":  urlSchema("サーバーがつなぐ先。env の秘密情報はこのオリジンで引く"),
					},
				},
				map[string]any{
					"type": "object", "additionalProperties": false, "required": []any{"url"},
					"properties": map[string]any{
						"url":     urlSchema("headers の秘密情報はこの URL のオリジンで引く"),
						"headers": valuesSchema,
					},
				},
			},
		},
	},
	Specs: []*op.Spec{
		{
			Name:   "mcp",
			Output: "ツールの structuredContent。なければ content の配列",
			Effect: true,
			Send:   true,
			Destination: func(written map[string]any) string {
				return fmt.Sprintf("mcp:%v/%v", written["server"], written["tool"])
			},
			Args: []*op.Arg{
				{Name: "server", Kind: op.Literal, Schema: op.NonEmptyString, Description: "設定の MCP サーバーの名前"},
				{Name: "tool", Kind: op.Literal, Schema: op.NonEmptyString},
				{Name: "args", Optional: true, Schema: map[string]any{"type": "object"}, Description: "ツールの引数"},
			},
			Run: run,
		},
	},
}

// server は設定の 1 つのサーバー。Command か URL のどちらかがある。
type server struct {
	Command string              `json:"command"`
	Args    []string            `json:"args"`
	Env     map[string]op.Value `json:"env"`
	Origin  string              `json:"origin"`
	URL     string              `json:"url"`
	Headers map[string]op.Value `json:"headers"`
}

func run(ctx context.Context, c *op.Call) (any, error) {
	name := c.String("server")
	s, err := op.Session(ctx, c.Env, "mcp:"+name, func(ctx context.Context) (*session, error) {
		return connect(ctx, c, name)
	})
	if err != nil {
		return nil, err
	}
	args, _ := c.Args["args"].(map[string]any)
	res, err := s.CallTool(ctx, &sdk.CallToolParams{Name: c.String("tool"), Arguments: args})
	if err != nil {
		return nil, s.explain(err)
	}
	if res.IsError {
		return nil, errors.New(text(res.Content))
	}
	if res.StructuredContent != nil {
		return normalize(res.StructuredContent)
	}
	return normalize(res.Content)
}

// session はつないだサーバー。
type session struct {
	*sdk.ClientSession
	// stderr はコマンドのサーバーの標準エラーの末尾。URL のサーバーでは nil。
	stderr *tail
}

// explain は、コマンドのサーバーなら、エラーに標準エラーの末尾を添える。
func (s *session) explain(err error) error {
	if out := s.stderr.String(); out != "" {
		return fmt.Errorf("%w\n標準エラー:\n%s", err, out)
	}
	return err
}

func connect(ctx context.Context, c *op.Call, name string) (*session, error) {
	servers, err := op.Settings[map[string]server](c.Env, "mcp")
	if err != nil {
		return nil, err
	}
	conf, ok := servers[name]
	if !ok {
		return nil, fmt.Errorf("未設定の MCP サーバーです: %s", name)
	}
	resolve := func(vals map[string]op.Value, rawOrigin, field string) (map[string]string, error) {
		out := make(map[string]string, len(vals))
		for k, v := range vals {
			text, err := c.Env.Reveal(ctx, v.V, rawOrigin)
			if err != nil {
				return nil, fmt.Errorf("MCP サーバー %s の %s.%s: %w", name, field, k, err)
			}
			out[k] = text
		}
		return out, nil
	}

	s := &session{}
	var transport sdk.Transport
	if conf.URL != "" {
		o, err := origin.Of(conf.URL)
		if err != nil {
			return nil, err
		}
		headers, err := resolve(conf.Headers, o, "headers")
		if err != nil {
			return nil, err
		}
		transport = &sdk.StreamableClientTransport{
			Endpoint:   conf.URL,
			HTTPClient: &http.Client{Transport: withHeaders{headers}},
		}
	} else {
		env, err := resolve(conf.Env, conf.Origin, "env")
		if err != nil {
			return nil, err
		}
		// 実行の途中で止めないよう、コマンドは呼び出しの ctx に結びつけない。止めるのは Close。
		cmd := exec.Command(conf.Command, conf.Args...)
		// 相対パスは実行の作業フォルダから読み書きさせる
		if cmd.Dir, err = filepath.Abs(c.Env.Workdir.Name()); err != nil {
			return nil, err
		}
		cmd.Env = os.Environ()
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		s.stderr = &tail{}
		cmd.Stderr = s.stderr
		hideWindow(cmd)
		transport = &sdk.CommandTransport{Command: cmd}
	}

	client := sdk.NewClient(&sdk.Implementation{Name: "agentic-andy", Version: "0"}, nil)
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, s.explain(fmt.Errorf("MCP サーバー %s につなげません: %w", name, err))
	}
	s.ClientSession = cs
	return s, nil
}

// withHeaders は、リクエストに設定のヘッダーを付ける。
type withHeaders struct{ headers map[string]string }

func (h withHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.headers {
		r.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// text はツールのエラーの内容を文字列にする。文字列の内容はそのまま、それ以外は JSON にして行に並べる。
func text(content []sdk.Content) string {
	lines := make([]string, 0, len(content))
	for _, c := range content {
		if t, ok := c.(*sdk.TextContent); ok {
			lines = append(lines, t.Text)
			continue
		}
		b, _ := json.Marshal(c)
		lines = append(lines, string(b))
	}
	if len(lines) == 0 {
		return "ツールが失敗しました"
	}
	return strings.Join(lines, "\n")
}

// normalize は値を encoding/json が any に読んだ形にそろえる。
func normalize(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(b, &out)
}

// tailSize は標準エラーを残す量。
const tailSize = 4096

// tail は書かれたものの末尾 tailSize バイトを残す。
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(p)
	if len(p) > tailSize {
		p = p[len(p)-tailSize:]
	}
	if over := len(t.buf) + len(p) - tailSize; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tail) String() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

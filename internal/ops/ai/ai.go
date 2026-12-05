// Package ai は、LLM と Jev(TypeSafe AI)を呼ぶ操作。
package ai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/macrat/agentic-andy/internal/agent"
	"github.com/macrat/agentic-andy/internal/engine"
	"github.com/macrat/agentic-andy/internal/llm"
	"github.com/macrat/agentic-andy/internal/opdoc"
	"github.com/macrat/agentic-andy/internal/ops/core"
	"github.com/macrat/agentic-andy/internal/ops/mcp"
	. "github.com/macrat/agentic-andy/internal/scenario"
)

// Ops は LLM と Jev の操作。
func Ops() []*engine.Op { return []*engine.Op{chat, jev} }

// SplitModel は "接続先/モデル" を分ける。
func SplitModel(ref string) (conn, model string, err error) {
	conn, model, ok := strings.Cut(ref, "/")
	if !ok || conn == "" || model == "" {
		return "", "", fmt.Errorf("model は \"接続先の名前/モデル名\" の形で書いてください(例: \"openai/gpt-5.1\")")
	}
	return conn, model, nil
}

// Client は設定の接続先から LLM のクライアントを作る。
func Client(svc engine.Services, conn string) (llm.Client, error) {
	c, err := svc.Connection(conn)
	if err != nil {
		return nil, err
	}
	if c.Provider == "typesafe" {
		return nil, fmt.Errorf("接続先 %s は Jev 用です。LLM には使えません", conn)
	}
	return llm.New(c.Provider, c.BaseURL, c.APIKey, nil)
}

var chatTools = []string{"run_scenario", "jev", "search_operations", "read_operation"}

var chat = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "llm.chat",
		Summary: "LLM に文章を作らせる・判断させる。schema を渡すとその形の JSON で答える",
		Doc: "model は \"接続先の名前/モデル名\"(接続先は設定で登録したもの)。images は作業フォルダの PNG/JPEG のパスの配列。" +
			"tools に送り先の一覧(オリジン、* を使える。\"jev\" や \"mcp:サーバー名\"、\"store\"、\"artifact\" も書ける)を渡すと、" +
			"LLM はツールで単発のシナリオを書いて実行できる(送り先は tools の中だけ)。tools の中に \"jev\" があれば Jev も呼べる。LLM はツールとして LLM を呼べない。",
		Args: []ArgSpec{{Name: "model", Type: TString, Required: true, Literal: true},
			{Name: "system", Type: TString}, {Name: "prompt", Type: TString, Required: true},
			{Name: "images", Type: TArray(TString)},
			{Name: "schema", Type: TMap(TUnknown), Literal: true, Doc: "答えの JSON Schema"},
			{Name: "tools", Type: TArray(TString), Literal: true, Doc: "LLM のツールが送ってよい送り先"}},
		Analyze: func(c *OpCheck) *Type {
			ref, _ := c.LitString("model")
			conn, _, err := SplitModel(ref)
			if err != nil {
				c.Errorf("%v", err)
				return TUnknown
			}
			in := c.Args("system", "prompt", "images")
			if c.Has("images") {
				in.Sources = append(in.Sources, c.Pool(PoolFile)...)
			}
			c.Send(DestLLM(conn), in)
			out := TString
			if s, ok := c.Lit("schema").(map[string]any); ok {
				out = FromSchema(s)
			}
			allow, ok := stringList(c.Lit("tools"))
			if c.IsLit("tools") && !ok {
				c.Errorf("tools は送り先の文字列の配列にしてください")
			}
			outSrc := []string{SrcLLM(conn)}
			if len(allow) > 0 {
				// ツールのシナリオは、LLM への入力や作業フォルダなどから読んだデータを、許した送り先へ送りうる。
				data := Value{Type: TUnknown, Sources: append(append(in.Sources, SrcLLM(conn), SrcStore, SrcArtifact), c.Pool(PoolFile)...)}
				for _, d := range allow {
					if d == DestLLM(conn) || strings.HasPrefix(d, "llm:") {
						c.Errorf("LLM はツールとして LLM を呼べません")
						continue
					}
					c.Send(d, data)
					outSrc = append(outSrc, d)
				}
				c.AddPool(PoolFile, outSrc)
			}
			c.Read(SrcLLM(conn), out)
			c.From(outSrc...)
			return out
		},
	},
	Sends: true,
	Run:   runChat,
}

func stringList(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, v == nil
	}
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, ok := x.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func runChat(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
	ref, _ := engine.ArgString(args, "model")
	conn, model, err := SplitModel(ref)
	if err != nil {
		return nil, err
	}
	client, err := Client(c.Env.Services, conn)
	if err != nil {
		return nil, err
	}
	prompt, err := engine.ArgString(args, "prompt")
	if err != nil {
		return nil, err
	}
	system, err := engine.ArgString(args, "system")
	if err != nil {
		return nil, err
	}
	paths, _ := stringList(args["images"])
	images, err := readImages(c, paths)
	if err != nil {
		return nil, err
	}
	schema, _ := args["schema"].(map[string]any)
	allow, _ := stringList(args["tools"])
	history := []llm.Message{{Role: "user", Text: prompt, Images: images}}
	c.Sent(DestLLM(conn), "LLM("+model+")に問い合わせました")

	var text string
	if len(allow) == 0 {
		res, err := client.Chat(ctx, llm.Request{Model: model, System: system, Messages: history, JSONSchema: schema})
		if err != nil {
			return nil, err
		}
		text = res.Text
	} else {
		a := &agent.Agent{Client: client, Model: model, System: system + "\n\n" + Guide, Tools: tools(c, allow), MaxTurns: 30}
		history, text, err = a.Run(ctx, history)
		if err != nil {
			return nil, err
		}
		if schema != nil {
			// ツールを使い終えたあと、決められた形で答え直させる。
			history = append(history, llm.Message{Role: "user", Text: "ここまでの結果を、指定の形の JSON で答えてください。"})
			res, err := client.Chat(ctx, llm.Request{Model: model, System: system, Messages: history, JSONSchema: schema})
			if err != nil {
				return nil, err
			}
			text = res.Text
		}
	}
	if schema == nil {
		return text, nil
	}
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		return nil, fmt.Errorf("LLM の答えが JSON として読めません: %w", err)
	}
	return v, nil
}

func readImages(c *engine.Call, paths []string) ([]llm.Image, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	root, err := core.OpenWork(c)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var out []llm.Image
	for _, p := range paths {
		clean, err := core.CleanPath(p)
		if err != nil {
			return nil, err
		}
		mime := map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg"}[strings.ToLower(path.Ext(clean))]
		if mime == "" {
			return nil, fmt.Errorf("画像 %s は PNG か JPEG でなければなりません", p)
		}
		data, err := root.ReadFile(clean)
		if err != nil {
			return nil, err
		}
		out = append(out, llm.Image{MIME: mime, Data: data})
	}
	return out, nil
}

// tools は llm.chat の LLM に渡すツール。
func tools(c *engine.Call, allow []string) []*agent.Tool {
	ops := c.Ops().Without("llm.chat")
	ts := []*agent.Tool{
		{Name: "search_operations", Summary: "シナリオで使える操作(MCP のツールを含む)を探す",
			Description: "語を含む操作の名前と説明の一覧を返す。query が空ならすべて。mcp_server を渡すと、そのシナリオの MCP サーバーのツールを返す。",
			Schema:      agent.Schema(map[string]any{"query": map[string]any{"type": "string"}, "mcp_server": map[string]any{"type": "string"}}),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct {
					Query     string `json:"query"`
					MCPServer string `json:"mcp_server"`
				}](raw)
				if err != nil {
					return "", err
				}
				if args.MCPServer != "" {
					if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, DestMCP(args.MCPServer)) }) {
						return "", fmt.Errorf("MCP サーバー %s は送り先として許されていません", args.MCPServer)
					}
					list, err := mcp.ListTools(ctx, c, args.MCPServer)
					return agent.JSON(list), err
				}
				return agent.JSON(opdoc.Search(ops, args.Query)), nil
			}},
		{Name: "read_operation", Summary: "操作の定義(引数と結果の型)を読む",
			Description: "操作の名前を渡すと、引数と結果の型を返す。",
			Schema:      agent.Schema(map[string]any{"name": map[string]any{"type": "string"}}, "name"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ Name string }](raw)
				if err != nil {
					return "", err
				}
				op, ok := ops[args.Name]
				if !ok {
					return "", fmt.Errorf("操作 %s はありません", args.Name)
				}
				return agent.JSON(opdoc.Define(op)), nil
			}},
		{Name: "run_scenario", Summary: "単発のシナリオを実行して出力を受け取る(送り先は許されたものだけ)",
			Description: "scenario にシナリオの JSON を渡す。許された送り先: " + strings.Join(allow, ", ") + "。この呼び出しの MCP サーバーの定義はシナリオの mcp に同じ名前で書く。",
			Schema:      agent.Schema(map[string]any{"scenario": map[string]any{"type": "object"}}, "scenario"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[struct{ Scenario json.RawMessage }](raw)
				if err != nil {
					return "", err
				}
				return runSub(ctx, c, ops, allow, args.Scenario)
			}},
	}
	if slices.Contains(allow, DestJev) {
		ts = append(ts, &agent.Tool{Name: "jev", Summary: "Jev(TypeSafe AI)に判定させる",
			Description: "state(判定の対象)と questions(名前→{type: noul|choice|score, instructions, criteria})を渡す。jev.judge 操作と同じ。",
			Schema: agent.Schema(map[string]any{"state": map[string]any{}, "questions": map[string]any{"type": "object"}},
				"state", "questions"),
			Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
				args, err := agent.Decode[map[string]any](raw)
				if err != nil {
					return "", err
				}
				v, err := runJev(ctx, c, args)
				return agent.JSON(v), err
			}})
	}
	return ts
}

func runSub(ctx context.Context, c *engine.Call, ops engine.Catalog, allow []string, raw json.RawMessage) (string, error) {
	sub, err := Parse(raw)
	if err != nil {
		return "", err
	}
	// MCP サーバーは、このシナリオで定義したものだけを使える。
	for name, def := range sub.MCP {
		own, ok := c.Scenario.MCP[name]
		if !ok || fmt.Sprint(*own) != fmt.Sprint(*def) {
			return "", fmt.Errorf("MCP サーバー %s は、元のシナリオの定義と同じでなければなりません", name)
		}
	}
	r := Check(sub, ops, CheckOptions{Forbid: map[string]string{"llm.chat": "LLM はツールとして LLM を呼べません"}})
	if err := r.Err(); err != nil {
		return "", err
	}
	for _, s := range r.Sends {
		if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, s.Dest) }) {
			return "", fmt.Errorf("送り先 %s は許されていません(許された送り先: %s)", s.Dest, strings.Join(allow, ", "))
		}
	}
	for _, u := range r.Secrets {
		if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, u.Origin) }) {
			return "", fmt.Errorf("秘密情報 %s %s は、許された送り先のものではありません", u.Origin, u.Name)
		}
	}
	out := c.RunScenario(ctx, sub, ops)
	if out.Status != engine.Succeeded {
		return "", fmt.Errorf("シナリオが止まりました(手順 %s): %s", out.Step, out.Error)
	}
	return agent.JSON(out.Output), nil
}

var jevAnswerType = map[string]*Type{
	"noul": TObject(map[string]*Type{"type": TString, "noul": TNumber}),
	"choice": TObject(map[string]*Type{"type": TString, "choice": TString, "confidence": TNumber,
		"probabilities": TMap(TNumber)}),
	"score": TObject(map[string]*Type{"type": TString, "score": TNumber, "confidence": TNumber,
		"legend": TString, "probabilities": TMap(TNumber)}),
}

var jev = &engine.Op{
	OpSpec: &OpSpec{
		Name:    "jev.judge",
		Summary: "Jev(TypeSafe AI)に判定させる。答えは問いの名前ごとの確率や選択",
		Doc: `questions は {"名前": {"type": "noul"(はい/いいえ。答えの noul ははいの確率) | "choice"(criteria に {選択肢: 説明}) | "score"(criteria に段階の説明の配列), "instructions": "問い"}}。` +
			"images は作業フォルダの PNG/JPEG のパスの配列で、state の中で \"$image0\" のように順番で参照する。connection は設定の接続先の名前(既定 typesafe)、model は既定 jev-latest。",
		Args: []ArgSpec{{Name: "state", Required: true, Doc: "判定の対象(文字列か JSON)"},
			{Name: "questions", Type: TMap(TUnknown), Required: true, Literal: true},
			{Name: "images", Type: TArray(TString)},
			{Name: "connection", Type: TString, Literal: true}, {Name: "model", Type: TString, Literal: true}},
		Analyze: func(c *OpCheck) *Type {
			qs, _ := c.Lit("questions").(map[string]any)
			fields := map[string]*Type{}
			for name, q := range qs {
				m, _ := q.(map[string]any)
				typ, _ := m["type"].(string)
				t, ok := jevAnswerType[typ]
				if !ok {
					c.Errorf("問い %s の type は noul・choice・score のどれかです", name)
					continue
				}
				fields[name] = t
			}
			in := c.Args("state", "images")
			if c.Has("images") {
				in.Sources = append(in.Sources, c.Pool(PoolFile)...)
			}
			c.Send(DestJev, in)
			out := TObject(fields)
			c.Read(DestJev, out)
			return out
		},
	},
	Sends: true,
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		return runJev(ctx, c, args)
	},
}

var jevHTTP = &http.Client{Timeout: 2 * time.Minute}

func runJev(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
	name, _ := args["connection"].(string)
	if name == "" {
		name = "typesafe"
	}
	conn, err := c.Env.Services.Connection(name)
	if err != nil {
		return nil, err
	}
	if conn.Provider != "typesafe" {
		return nil, fmt.Errorf("接続先 %s は Jev(typesafe)ではありません", name)
	}
	model, _ := args["model"].(string)
	if model == "" {
		model = "jev-latest"
	}
	body := map[string]any{"model": model, "state": args["state"], "questions": args["questions"]}
	paths, _ := stringList(args["images"])
	images, err := readImages(c, paths)
	if err != nil {
		return nil, err
	}
	if len(images) > 0 {
		assets := map[string]any{}
		for i, img := range images {
			assets[fmt.Sprintf("$image%d", i)] = map[string]any{"type": "image", "format": strings.TrimPrefix(img.MIME, "image/"),
				"data_base64": base64.StdEncoding.EncodeToString(img.Data)}
		}
		body["assets"] = assets
	}
	data, _ := json.Marshal(body)
	base := conn.BaseURL
	if base == "" {
		base = "https://api.typesafe.ai/v1"
	}
	var res *http.Response
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+"/systemone", bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+conn.APIKey)
		req.Header.Set("Content-Type", "application/json")
		if len(images) > 0 {
			req.Header.Set("TypeSafe-Danger-Zone-Images", "true")
		}
		res, err = jevHTTP.Do(req)
		if err != nil {
			return nil, err
		}
		if (res.StatusCode == 429 || res.StatusCode == 529) && attempt < 2 {
			res.Body.Close()
			select {
			case <-time.After(time.Duration(1<<attempt) * time.Second):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		break
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil {
		return nil, err
	}
	c.Sent(DestJev, "Jev に判定させました")
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Jev が %s を返しました: %s", res.Status, bytes.TrimSpace(raw))
	}
	var out struct {
		Answers map[string]any `json:"answers"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Answers == nil {
		return nil, errors.New("Jev の答えを読めません")
	}
	return out.Answers, nil
}

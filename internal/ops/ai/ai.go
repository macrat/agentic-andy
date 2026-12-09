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
	"net/http/httptrace"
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

// ProviderJev は Jev(TypeSafe AI)の接続の種類。jev.judge は、connection を省くとこの名前の接続を使う。
const ProviderJev = "typesafe"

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
	return newClient(svc, conn, nil)
}

func newClient(svc engine.Services, conn string, hc *http.Client) (llm.Client, error) {
	c, err := svc.Connection(conn)
	if err != nil {
		return nil, err
	}
	if c.Provider == ProviderJev {
		return nil, fmt.Errorf("接続先 %s は Jev 用です。LLM には使えません", conn)
	}
	return llm.New(c.Provider, c.BaseURL, c.APIKey, hc)
}

// onDelivered は、相手につないだ要求ごとに delivered を呼ぶ HTTP クライアント。
// つないだなら、返事が来なくても(時間切れや中止でも)相手にデータが届いているかもしれないので、届いたものとみなす。
func onDelivered(base *http.Client, delivered func()) *http.Client {
	hc := *base
	rt := hc.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	hc.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		// 返事を待つ間に落ちても残るよう、つないだときに記録する。
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { delivered() }}
		return rt.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	})
	return &hc
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

var chat = &engine.Op{
	OpSpec: &OpSpec{
		Name:      "llm.chat",
		Summary:   "LLM に文章を作らせる・判断させる。schema を渡すとその形の JSON で答える",
		Output:    TUnknown,
		OutputDoc: "schema がなければ答えの文字列。schema があれば、その形の値",
		Doc: "model は \"接続先の名前/モデル名\"(使える組み合わせは、コーディネーターの list_models で調べられる)。images は作業フォルダの PNG/JPEG のパスの配列。" +
			"tools に送り先の一覧(オリジン、* を使える。\"jev\" や \"mcp:サーバー名\"、\"store\"、\"artifact\" も書ける)を渡すと、" +
			"LLM はツールで単発のシナリオを書いて実行できる(送り先は tools の中だけ)。tools の中に \"jev\" があれば Jev も呼べる。LLM はツールとして LLM を呼べない。",
		Args: []ArgSpec{{Name: "model", Type: TString, Required: true, Literal: true},
			{Name: "system", Type: TString}, {Name: "prompt", Type: TString, Required: true},
			{Name: "images", Type: TArray(TString)},
			{Name: "schema", Type: TMap(TUnknown), Literal: true, Doc: "答えの JSON Schema"},
			{Name: "tools", Type: TArray(TString), Literal: true, Doc: "LLM のツールが送ってよい送り先(アプリのチャットに送らせるなら \"chat\")"}},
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
			allow, ok := engine.StringList(c.Lit("tools"))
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
					if d == DestChat {
						c.Chat()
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
	Run: runChat, // 送るのはツールのシナリオだけ(engine.Op.Sends)
}

func runChat(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
	ref, _ := engine.ArgString(args, "model")
	conn, model, err := SplitModel(ref)
	if err != nil {
		return nil, err
	}
	client, err := newClient(c.Env.Services, conn, onDelivered(http.DefaultClient, func() {
		c.Shared(DestLLM(conn), "LLM("+model+")に問い合わせました")
	}))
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
	paths, _ := engine.StringList(args["images"])
	images, err := readImages(c, paths)
	if err != nil {
		return nil, err
	}
	schema, _ := args["schema"].(map[string]any)
	allow, _ := engine.StringList(args["tools"])
	history := []llm.Message{{Role: "user", Text: prompt, Images: images}}

	var text string
	if len(allow) == 0 {
		res, err := client.Chat(ctx, llm.Request{Model: model, System: system, Messages: history, JSONSchema: schema})
		if err != nil {
			return nil, err
		}
		text = res.Text
	} else {
		a := &agent.Agent{Client: client, Model: model, System: system, Tools: tools(c, allow), MaxTurns: 30}
		if schema != nil {
			_, text, err = a.RunStructured(ctx, history, schema)
		} else {
			_, text, err = a.Run(ctx, history)
		}
		if err != nil {
			return nil, err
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
		data, err := core.ReadWork(c, clean)
		if err != nil {
			return nil, err
		}
		out = append(out, llm.Image{MIME: mime, Data: data})
	}
	return out, nil
}

type subScenarioArgs struct {
	Scenario json.RawMessage `json:"scenario" jsonschema:"シナリオ"`
}

type jevArgs struct {
	State      any            `json:"state" jsonschema:"判定の対象(文字列か JSON)"`
	Questions  map[string]any `json:"questions" jsonschema:"問いの名前と問い"`
	Images     []string       `json:"images,omitempty" jsonschema:"作業フォルダの PNG/JPEG のパス。state の中で $image0 のように順番で参照する"`
	Connection string         `json:"connection,omitempty" jsonschema:"設定の Jev の接続先の名前(既定 typesafe)"`
	Model      string         `json:"model,omitempty" jsonschema:"既定 jev-latest"`
}

// tools は llm.chat の LLM に渡すツール。
func tools(c *engine.Call, allow []string) []*agent.Tool {
	ops := c.Ops().Without("llm.chat")
	run := agent.NewTool("run_scenario", "単発のシナリオを実行して出力を受け取る。scenario にシナリオの JSON を渡す。許された送り先: "+
		strings.Join(allow, ", ")+"。MCP サーバーは mcp を書かずに、元のシナリオで定義した名前で使う。",
		func(ctx context.Context, in subScenarioArgs) (string, error) {
			return runSub(ctx, c, ops, allow, in.Scenario)
		})
	run.Guide = Guide
	ts := append(opdoc.Tools(ops, func(ctx context.Context, server string) (any, error) {
		if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, DestMCP(server)) }) {
			return nil, fmt.Errorf("MCP サーバー %s は送り先として許されていません", server)
		}
		if err := c.Unrecorded(); err != nil {
			return nil, err
		}
		return mcp.ListTools(ctx, c, server)
	}), run)
	if slices.Contains(allow, DestJev) {
		ts = append(ts, agent.NewTool("jev", "Jev(TypeSafe AI)に判定させる。"+
			"state(判定の対象)と questions(名前→{type: noul|choice|score, instructions, criteria})を渡す。jev.judge 操作と同じ。",
			func(ctx context.Context, in jevArgs) (string, error) {
				if err := c.Unrecorded(); err != nil {
					return "", err
				}
				images := make([]any, len(in.Images))
				for i, p := range in.Images {
					images[i] = p
				}
				v, err := runJev(ctx, c, map[string]any{"state": in.State, "questions": in.Questions, "images": images,
					"connection": in.Connection, "model": in.Model})
				return agent.JSON(v), err
			}))
	}
	return ts
}

func runSub(ctx context.Context, c *engine.Call, ops engine.Catalog, allow []string, raw json.RawMessage) (string, error) {
	sub, err := Parse(raw)
	if err != nil {
		return "", err
	}
	// MCP サーバーは、元のシナリオで定義したものを使う(接続は名前で共有するので、定義し直させない)。
	if len(sub.MCP) > 0 {
		return "", errors.New("mcp は書けません。元のシナリオで定義した MCP サーバーを名前で使ってください")
	}
	sub.MCP = c.Scenario.MCP
	r := Check(sub, ops, CheckOptions{})
	if err := r.Err(); err != nil {
		return "", err
	}
	for _, s := range r.Sends {
		if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, s.Dest) }) {
			return "", fmt.Errorf("送り先 %s は許されていません(許された送り先: %s)", s.Dest, strings.Join(allow, ", "))
		}
	}
	if r.Chat && !slices.Contains(allow, DestChat) {
		return "", fmt.Errorf("チャットへの送信は許されていません(許された送り先: %s)", strings.Join(allow, ", "))
	}
	for _, u := range r.Secrets {
		if !slices.ContainsFunc(allow, func(p string) bool { return MatchDest(p, u.Origin) }) {
			return "", fmt.Errorf("秘密情報 %s %s は、許された送り先のものではありません", u.Origin, u.Name)
		}
	}
	out := c.RunScenario(ctx, sub, ops)
	if out.Status != engine.Succeeded {
		return "", fmt.Errorf("シナリオが止まりました(ステップ %s): %s", out.Step, out.Error)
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
		Name:      "jev.judge",
		Summary:   "Jev(TypeSafe AI)に判定させる。答えは問いの名前ごとの確率や選択",
		Output:    TMap(TUnknown),
		OutputDoc: "問いの名前ごとの答え(形は doc)",
		Doc: `questions は {"名前": {"type": "noul"(はい/いいえ。答えの noul ははいの確率) | "choice"(criteria に {選択肢: 説明}) | "score"(criteria に段階の説明の配列), "instructions": "問い"}}。` +
			"images は作業フォルダの PNG/JPEG のパスの配列で、state の中で \"$image0\" のように順番で参照する。connection は設定の接続先の名前(既定 typesafe)、model は既定 jev-latest。" +
			`結果は {"問いの名前": 答え}。noul の答えは {"type": "noul", "noul": はいの確率(0〜1)}。` +
			`choice は {"type": "choice", "choice": 選んだ選択肢, "confidence": 確信度, "probabilities": {選択肢: 確率}}。` +
			`score は {"type": "score", "score": 選んだ段階(criteria の 0 から数えた位置), "confidence": 確信度, "legend": その段階の説明, "probabilities": {"段階の位置": 確率}}。`,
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
	Run: func(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
		return runJev(ctx, c, args)
	},
}

var jevHTTP = &http.Client{Timeout: 2 * time.Minute}

func runJev(ctx context.Context, c *engine.Call, args map[string]any) (any, error) {
	name, err := engine.ArgString(args, "connection")
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = ProviderJev
	}
	conn, err := c.Env.Services.Connection(name)
	if err != nil {
		return nil, err
	}
	if conn.Provider != ProviderJev {
		return nil, fmt.Errorf("接続先 %s は Jev(typesafe)ではありません", name)
	}
	model, err := engine.ArgString(args, "model")
	if err != nil {
		return nil, err
	}
	if model == "" {
		model = "jev-latest"
	}
	body := map[string]any{"model": model, "state": args["state"], "questions": args["questions"]}
	paths, _ := engine.StringList(args["images"])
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
	hc := onDelivered(jevHTTP, func() { c.Shared(DestJev, "Jev に判定させました") })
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
		res, err = hc.Do(req)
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

package llm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

// openAIClient は Chat Completions API を呼ぶ。OpenAI 互換のサーバー (ローカル LLM など) にも使う。
type openAIClient struct {
	client openai.Client
	// compatible は OpenAI 互換サーバーかどうか。
	// 互換サーバーは新しい max_completion_tokens を知らないことが多いので、max_tokens を送る。
	compatible bool
}

func newOpenAI(baseURL, apiKey string, httpClient *http.Client, compatible bool) *openAIClient {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1/"
	}
	opts := []option.RequestOption{
		option.WithBaseURL(baseURL),
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(maxRetries),
		option.WithMiddleware(errorObject),
	}
	if compatible {
		// 環境変数の OpenAI の組織やプロジェクトを、別のサーバーに送らない。
		opts = append(opts, option.WithHeaderDel("OpenAI-Organization"), option.WithHeaderDel("OpenAI-Project"))
	}
	if httpClient != nil {
		opts = append(opts, option.WithHTTPClient(httpClient))
	}
	return &openAIClient{client: openai.NewClient(opts...), compatible: compatible}
}

// errorObject は、OpenAI の形でないエラーの返事({"error": "..."} や {"detail": "..."})の文を、OpenAI の形の
// error.message に入れる。SDK は error がオブジェクトでないと返事を読めず、error.message からしかエラーの文を拾わないため。
func errorObject(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	if err != nil || res.StatusCode < 400 || res.Body == nil {
		return res, err
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil { // 読み切れなかったことは、SDK が本文を読むときに同じエラーで知る
		res.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), failingReader{err}))
		return res, nil
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	var v map[string]json.RawMessage
	if json.Unmarshal(body, &v) != nil || v == nil {
		return res, nil
	}
	var obj map[string]json.RawMessage
	isObj := json.Unmarshal(v["error"], &obj) == nil && obj != nil
	var current string
	if isObj && json.Unmarshal(obj["message"], &current) == nil && current != "" && !strings.EqualFold(current, http.StatusText(res.StatusCode)) {
		return res, nil
	}
	// 文の項目をすべてつなぐ。ステータスの名前だけの文(文字列の error に多い)は除く。
	var texts []string
	for _, raw := range []json.RawMessage{obj["message"], v["message"], v["detail"], v["errors"], v["error"]} {
		if t := messageText(raw); t != "" && !strings.EqualFold(t, http.StatusText(res.StatusCode)) && !slices.Contains(texts, t) {
			texts = append(texts, t)
		}
	}
	msg := strings.Join(texts, "; ")
	if _, ok := v["error"]; msg == "" && (!ok || isObj) {
		return res, nil // SDK が読める
	}
	if !isObj {
		obj = map[string]json.RawMessage{}
	}
	if obj["message"], err = json.Marshal(msg); err != nil {
		return nil, err
	}
	if v["error"], err = json.Marshal(obj); err != nil {
		return nil, err
	}
	if body, err = json.Marshal(v); err != nil {
		return nil, err
	}
	res.Body = io.NopCloser(bytes.NewReader(body))
	res.ContentLength = int64(len(body))
	res.Header.Del("Content-Length")
	return res, nil
}

// failingReader は、読むと err を返す。
type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func (c *openAIClient) Chat(ctx context.Context, req Request) (*Response, error) {
	if err := checkMessages(req.Messages); err != nil {
		return nil, err
	}
	params := openai.ChatCompletionNewParams{Model: req.Model}
	if req.System != "" {
		params.Messages = append(params.Messages, openai.SystemMessage(req.System))
	}
	for _, m := range req.Messages {
		params.Messages = append(params.Messages, openAIMessage(m))
	}
	// 会話の中の呼び出しにツールの定義は要らず、JSON の答えとツールを一緒に受け付けないサーバーがあるので、呼ばせないときは渡さない。
	for _, t := range req.Tools {
		if req.NoToolCalls {
			break
		}
		def := shared.FunctionDefinitionParam{Name: t.Name, Parameters: toolSchema(t)}
		if t.Description != "" {
			def.Description = openai.String(t.Description)
		}
		params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(def))
	}
	if req.JSONSchema != nil {
		params.ResponseFormat.OfJSONSchema = &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
				Name:   "output",
				Schema: req.JSONSchema,
				Strict: openai.Bool(false),
			},
		}
	}
	if req.MaxTokens > 0 {
		if c.compatible {
			params.MaxTokens = openai.Int(int64(req.MaxTokens))
		} else {
			params.MaxCompletionTokens = openai.Int(int64(req.MaxTokens))
		}
	}

	res, err := c.client.Chat.Completions.New(ctx, params)
	if err != nil {
		return nil, explainOpenAI(err)
	}
	if len(res.Choices) == 0 {
		return nil, fmt.Errorf("LLM の答えに choices がありません")
	}
	msg := res.Choices[0].Message
	if msg.Content == "" && msg.Refusal != "" && len(msg.ToolCalls) == 0 {
		return nil, fmt.Errorf("LLM が答えるのを断りました: %s", msg.Refusal)
	}
	out := &Response{Text: msg.Content}
	for _, tc := range msg.ToolCalls {
		if tc.Type != "" && tc.Type != "function" {
			continue
		}
		id := tc.ID
		if id == "" { // ID を付けない互換サーバーがある。答えを呼び出しに結び付けるため、こちらで付ける
			b := make([]byte, 8)
			rand.Read(b)
			id = fmt.Sprintf("call_%x", b)
		}
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:   id,
			Name: tc.Function.Name,
			Args: parseArgs(tc.Function.Arguments),
		})
	}
	return out, nil
}

func openAIMessage(m Message) openai.ChatCompletionMessageParamUnion {
	switch m.Role {
	case "assistant":
		var a openai.ChatCompletionAssistantMessageParam
		if m.Text != "" || len(m.ToolCalls) == 0 {
			a.Content.OfString = openai.String(m.Text)
		}
		for _, tc := range m.ToolCalls {
			a.ToolCalls = append(a.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
					ID: tc.ID,
					Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      tc.Name,
						Arguments: string(argsJSON(tc.Args)),
					},
				},
			})
		}
		return openai.ChatCompletionMessageParamUnion{OfAssistant: &a}
	case "tool":
		return openai.ToolMessage(m.Text, m.ToolCallID)
	default:
		if len(m.Images) == 0 {
			return openai.UserMessage(m.Text)
		}
		var parts []openai.ChatCompletionContentPartUnionParam
		if m.Text != "" {
			parts = append(parts, openai.TextContentPart(m.Text))
		}
		for _, img := range m.Images {
			parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{
				URL: "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data),
			}))
		}
		return openai.UserMessage(parts)
	}
}

// explainOpenAI は、API のエラーに相手が返した説明を添える(SDK のエラーの文にはステータスコードしかない)。
// 説明はモデル名のエラーや利用枠の不足など、利用者が直すのに要るもの。
func explainOpenAI(err error) error {
	var apierr *openai.Error
	if errors.As(err, &apierr) && apierr.Message != "" {
		return fmt.Errorf("%w: %s", err, apierr.Message)
	}
	return err
}

// notChat は、OpenAI の一覧にある、Chat Completions で使えないモデルの名前に含まれる語(一覧にはモデルの用途がない)。
var notChat = []string{"embedding", "tts", "whisper", "transcribe", "dall-e", "image", "moderation", "realtime", "babbage", "davinci", "instruct", "sora",
	"-pro", "codex", "computer-use", "deep-research"}

// chatModel は、Chat Completions で使えそうなモデルか。ファインチューニングしたモデル(ft:元のモデル:...)は元のモデルで決める。
// 提供元の付いた名前(google/gemini-2.5-pro のように、OpenAI の形の URL で別のサーバーにつないだもの)は、OpenAI の名前の決まりで決めない。
func chatModel(id string) bool {
	if strings.Contains(id, "/") {
		return true
	}
	if base, ok := strings.CutPrefix(id, "ft:"); ok {
		id, _, _ = strings.Cut(base, ":")
	}
	return !slices.ContainsFunc(notChat, func(w string) bool { return strings.Contains(id, w) })
}

func (c *openAIClient) Models(ctx context.Context) ([]string, error) {
	var names []string
	it := c.client.Models.ListAutoPaging(ctx)
	for it.Next() {
		if id := it.Current().ID; c.compatible || chatModel(id) {
			names = append(names, id)
		}
	}
	if err := it.Err(); err != nil {
		// OpenAI 互換のサーバーには、一覧の API がないものがある。OpenAI の鍵には、一覧を読む権限のないものがある。
		return nil, explainOpenAI(withoutModelList(err, openAIStatus, func() error {
			_, err := c.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{}, option.WithMaxRetries(0))
			return err
		}, func(err error) bool {
			// モデルがないという 404 を返すサーバーもある(Ollama など)。それは API があるということ。
			return notFound(err) && !aboutModel(err)
		}))
	}
	return names, nil
}

// openAIStatus は API のエラーの HTTP のステータス。返事がなければ 0。
func openAIStatus(err error) int {
	if apierr := (*openai.Error)(nil); errors.As(err, &apierr) {
		return apierr.StatusCode
	}
	return 0
}

// aboutModel は、モデルがないというエラーか。
func aboutModel(err error) bool {
	apierr := (*openai.Error)(nil)
	if !errors.As(err, &apierr) || apierr.Response == nil || apierr.Response.Body == nil {
		return false
	}
	// RawJSON は error の中身だけなので、返事の本文の全体を読む。SDK と errorObject は本文を読み直せる形で
	// Response に戻しているので、読んだあとも同じ形に戻す。
	body, rerr := io.ReadAll(apierr.Response.Body)
	apierr.Response.Body = io.NopCloser(bytes.NewReader(body))
	return rerr == nil && modelNotFound(body)
}

// notFound は、API がない(404・405)という返事か。
func notFound(err error) bool {
	s := openAIStatus(err)
	return s == http.StatusNotFound || s == http.StatusMethodNotAllowed
}

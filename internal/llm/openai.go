package llm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
		out.ToolCalls = append(out.ToolCalls, ToolCall{
			ID:   tc.ID,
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
func chatModel(id string) bool {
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
	// OpenAI 互換のサーバーには、一覧の API がないものがある。URL のまちがいと見分けるため、答えを作る API があるかを確かめる。
	if c.compatible && notFound(it.Err()) {
		// 空の要求なので、API があれば要求のエラーが返る(要求のエラーは、やり直しても同じ)。
		_, err := c.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{}, option.WithMaxRetries(0))
		// モデルがないという 404 を返すサーバーもある(Ollama など)。それは API があるということ。
		if notFound(err) && !aboutModel(err) {
			return nil, explainOpenAI(it.Err())
		}
		// 鍵が違う・使えない・混んでいる・相手が動いていないときは、つながっているとはいえない。
		if apierr := (*openai.Error)(nil); errors.As(err, &apierr) && (apierr.StatusCode == http.StatusUnauthorized || apierr.StatusCode == http.StatusForbidden ||
			apierr.StatusCode == http.StatusTooManyRequests || apierr.StatusCode >= 500) {
			return nil, explainOpenAI(err)
		}
		if apierr := (*openai.Error)(nil); err != nil && !errors.As(err, &apierr) { // 返事がない
			return nil, err
		}
		return nil, ErrNoModelList
	}
	return names, explainOpenAI(it.Err())
}

// aboutModel は、モデルがないというエラーか(OpenAI の形の error.message で、model と not found を含む)。
func aboutModel(err error) bool {
	apierr := (*openai.Error)(nil)
	if !errors.As(err, &apierr) {
		return false
	}
	msg := strings.ToLower(apierr.Message)
	return strings.Contains(msg, "model") && strings.Contains(msg, "not found") || apierr.Code == "model_not_found"
}

// notFound は、API がない(404・405)という返事か。
func notFound(err error) bool {
	apierr := (*openai.Error)(nil)
	return errors.As(err, &apierr) && (apierr.StatusCode == http.StatusNotFound || apierr.StatusCode == http.StatusMethodNotAllowed)
}

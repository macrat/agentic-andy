package llm

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// anthropicMaxTokens は MaxTokens が 0 のときに送る値。Anthropic は max_tokens を必須にしている。
const anthropicMaxTokens = 8192

type anthropicClient struct {
	client anthropic.Client
}

func newAnthropic(baseURL, apiKey string, httpClient *http.Client) *anthropicClient {
	if baseURL == "" {
		baseURL = "https://api.anthropic.com/"
	}
	opts := []option.RequestOption{
		// 環境変数の鍵や URL を混ぜず、渡されたものだけを使う。
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(baseURL),
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(maxRetries),
	}
	if httpClient != nil {
		opts = append(opts, option.WithHTTPClient(httpClient))
	}
	return &anthropicClient{client: anthropic.NewClient(opts...)}
}

func (c *anthropicClient) Chat(ctx context.Context, req Request) (*Response, error) {
	if err := checkMessages(req.Messages); err != nil {
		return nil, err
	}
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(req.Model),
		MaxTokens: anthropicMaxTokens,
		Messages:  anthropicMessages(req.Messages),
	}
	if req.MaxTokens > 0 {
		params.MaxTokens = int64(req.MaxTokens)
	}
	if req.System != "" {
		params.System = []anthropic.TextBlockParam{{Text: req.System}}
	}
	for _, t := range req.Tools {
		tool := anthropic.ToolParam{
			Name:        t.Name,
			InputSchema: anthropic.ToolInputSchemaParam{ExtraFields: toolSchema(t)},
		}
		if t.Description != "" {
			tool.Description = anthropic.String(t.Description)
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &tool})
	}
	// 会話にツールの呼び出しがあれば、ツールの定義が要る。呼ばせないときは tool_choice で止める。
	if req.NoToolCalls && len(params.Tools) > 0 {
		params.ToolChoice = anthropic.ToolChoiceUnionParam{OfNone: &anthropic.ToolChoiceNoneParam{}}
	}
	if req.JSONSchema != nil {
		// Anthropic の JSON 出力は、使えるスキーマの書き方が限られている
		// (object には additionalProperties: false が要る、など)。SDK の変換で合わせる。
		params.OutputConfig.Format = anthropic.JSONOutputFormatParam{
			Schema: anthropic.BetaJSONSchemaOutputFormat(req.JSONSchema).Schema.(map[string]any),
		}
	}

	res, err := c.client.Messages.New(ctx, params)
	if err != nil {
		return nil, err
	}
	if res.StopReason == anthropic.StopReasonRefusal {
		return nil, fmt.Errorf("LLM が答えるのを断りました: %s", res.StopDetails.Explanation)
	}
	out := &Response{}
	var text strings.Builder
	for _, block := range res.Content {
		switch b := block.AsAny().(type) {
		case anthropic.TextBlock:
			text.WriteString(b.Text)
		case anthropic.ToolUseBlock:
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Args: argsJSON(b.Input)})
		}
	}
	out.Text = text.String()
	return out, nil
}

// anthropicMessages は会話を Anthropic の形にする。
// tool の発言は user の発言の中の tool_result にする。
// Anthropic は同じ役割の発言が続くのを嫌うので、続いたものは 1 つにまとめる。
func anthropicMessages(msgs []Message) []anthropic.MessageParam {
	type turn struct {
		assistant bool
		blocks    []anthropic.ContentBlockParamUnion
	}
	var turns []turn
	for _, m := range msgs {
		assistant := false
		var blocks []anthropic.ContentBlockParamUnion
		switch m.Role {
		case "assistant":
			assistant = true
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Text))
			}
			for _, tc := range m.ToolCalls {
				blocks = append(blocks, anthropic.NewToolUseBlock(tc.ID, argsJSON(tc.Args), tc.Name))
			}
		case "tool":
			result := anthropic.ToolResultBlockParam{ToolUseID: m.ToolCallID}
			if m.Text != "" {
				result.Content = []anthropic.ToolResultBlockParamContentUnion{{OfText: &anthropic.TextBlockParam{Text: m.Text}}}
			}
			blocks = append(blocks, anthropic.ContentBlockParamUnion{OfToolResult: &result})
		default:
			for _, img := range m.Images {
				blocks = append(blocks, anthropic.NewImageBlockBase64(img.MIME, base64.StdEncoding.EncodeToString(img.Data)))
			}
			if m.Text != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Text))
			}
		}
		if len(blocks) == 0 {
			// 空の発言は送れないので飛ばす。
			continue
		}
		if n := len(turns); n > 0 && turns[n-1].assistant == assistant {
			turns[n-1].blocks = append(turns[n-1].blocks, blocks...)
			continue
		}
		turns = append(turns, turn{assistant, blocks})
	}
	out := make([]anthropic.MessageParam, len(turns))
	for i, t := range turns {
		if t.assistant {
			out[i] = anthropic.NewAssistantMessage(t.blocks...)
		} else {
			out[i] = anthropic.NewUserMessage(t.blocks...)
		}
	}
	return out
}

func (c *anthropicClient) Models(ctx context.Context) ([]string, error) {
	var names []string
	it := c.client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	for it.Next() {
		names = append(names, it.Current().ID)
	}
	if err := it.Err(); err != nil {
		// Anthropic 互換のゲートウェイには、一覧の API がないものがある。
		return nil, withoutModelList(err, anthropicStatus, func() error {
			_, err := c.client.Messages.New(ctx, anthropic.MessageNewParams{}, option.WithMaxRetries(0))
			return err
		}, func(err error) bool {
			// モデルがないという 404 を返すゲートウェイもある。それは API があるということ。
			// 見るのは返事の本文だけ(エラーの文には要求の URL も入る)。
			s := anthropicStatus(err)
			apierr := (*anthropic.Error)(nil)
			aboutModel := errors.As(err, &apierr) && modelNotFound(apierr.Message+" "+apierr.RawJSON())
			return (s == http.StatusNotFound || s == http.StatusMethodNotAllowed) && !aboutModel
		})
	}
	return names, nil
}

// anthropicStatus は API のエラーの HTTP のステータス。返事がなければ 0。
func anthropicStatus(err error) int {
	if apierr := (*anthropic.Error)(nil); errors.As(err, &apierr) {
		return apierr.StatusCode
	}
	return 0
}

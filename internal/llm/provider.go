package llm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	aoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go/v3"
	ooption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
	"google.golang.org/genai"
)

// request は LLM への問い合わせ。ツールがあれば、LLM が呼んだツールを動かして結果を返すことを、
// LLM がツールを呼ばずに答えるまで繰り返す。
type request struct {
	baseURL string
	// apiKey が空なら、認証の情報を送らない。
	apiKey string
	model  string
	system string
	// turns は会話。user から始まり、user と assistant が交互に並ぶ(normalize で整える)。
	turns []Turn
	tools []tool
	// schema があれば、それに合う JSON を出させる。
	schema    map[string]any
	maxTokens int64
}

// api は LLM の API の種類ごとの問い合わせ方と、公式の接続先(書き方は各 SDK のベース URL のとおり)。
// どの問い合わせ方も SDK が環境変数から読む API キーや接続先を使わない。
// 設定した接続先に、その接続先のオリジンで登録した API キーだけを送るため。
type api struct {
	generate func(ctx context.Context, r request) (string, error)
	baseURL  string
}

var apis = map[string]api{
	"anthropic": {generateAnthropic, "https://api.anthropic.com/"},
	"openai":    {generateOpenAI, "https://api.openai.com/v1/"},
	"google":    {generateGoogle, "https://generativelanguage.googleapis.com/"},
}

// anthropicMaxTokens は Anthropic が必ず求める出力の上限の既定値。
const anthropicMaxTokens = 16384

// maxRounds は、1 回の問い合わせの中でツールを呼ぶ回数の上限。LLM が呼び続けて止まらないのを防ぐ。
const maxRounds = 50

var errTooManyRounds = fmt.Errorf("LLM がツールを %d 回呼んでも答えを出しませんでした", maxRounds)

func generateAnthropic(ctx context.Context, r request) (string, error) {
	opts := []aoption.RequestOption{
		aoption.WithoutEnvironmentDefaults(),
		aoption.WithHTTPClient(http.DefaultClient),
		aoption.WithBaseURL(r.baseURL),
	}
	if r.apiKey != "" {
		opts = append(opts, aoption.WithAPIKey(r.apiKey))
	}
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(r.model),
		MaxTokens: anthropicMaxTokens,
	}
	for _, t := range r.turns {
		if t.Role == Assistant {
			params.Messages = append(params.Messages, anthropic.NewAssistantMessage(anthropic.NewTextBlock(t.Text)))
			continue
		}
		var blocks []anthropic.ContentBlockParamUnion
		for _, f := range t.Files {
			data := base64.StdEncoding.EncodeToString(f.Data)
			if f.MediaType == "application/pdf" {
				blocks = append(blocks, anthropic.NewDocumentBlock(anthropic.Base64PDFSourceParam{Data: data}))
			} else {
				blocks = append(blocks, anthropic.NewImageBlockBase64(f.MediaType, data))
			}
		}
		params.Messages = append(params.Messages, anthropic.NewUserMessage(append(blocks, anthropic.NewTextBlock(t.Text))...))
	}
	if r.system != "" {
		params.System = []anthropic.TextBlockParam{{Text: r.system}}
	}
	for _, t := range r.tools {
		extra := maps.Clone(t.Schema)
		props, required := extra["properties"], requiredOf(extra)
		for _, k := range []string{"type", "properties", "required"} {
			delete(extra, k)
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: &anthropic.ToolParam{
			Name:        t.Name,
			Description: anthropic.String(t.Description),
			InputSchema: anthropic.ToolInputSchemaParam{Properties: props, Required: required, ExtraFields: extra},
		}})
	}
	if r.maxTokens > 0 {
		params.MaxTokens = r.maxTokens
	}
	if r.schema != nil {
		// 構造化出力が受け付けない書き方を SDK が受け付ける形に直す。元の schema では後で確かめる。
		params.OutputConfig.Format.Schema, _ = anthropic.BetaJSONSchemaOutputFormat(r.schema).Schema.(map[string]any)
	}
	service := anthropic.NewMessageService(opts...)
	for range maxRounds {
		msg, err := streamAnthropic(ctx, service, params)
		if err != nil {
			return "", err
		}
		switch msg.StopReason {
		case anthropic.StopReasonEndTurn:
			var text strings.Builder
			for _, b := range msg.Content {
				if b.Type == "text" {
					text.WriteString(b.Text)
				}
			}
			return text.String(), nil
		case anthropic.StopReasonToolUse:
			var results []anthropic.ContentBlockParamUnion
			for _, b := range msg.Content {
				if b.Type == "tool_use" {
					output, failed := callTool(ctx, r.tools, b.Name, b.Input)
					results = append(results, anthropic.NewToolResultBlock(b.ID, output, failed))
				}
			}
			params.Messages = append(params.Messages, msg.ToParam(), anthropic.NewUserMessage(results...))
		default:
			return "", stopped(string(msg.StopReason), msg.StopReason == anthropic.StopReasonMaxTokens)
		}
	}
	return "", errTooManyRounds
}

// streamAnthropic は 1 回問い合わせる。出力が長いと待ち時間が長くなるので、SDK が勧めるストリーミングで受ける。
func streamAnthropic(ctx context.Context, service anthropic.MessageService, params anthropic.MessageNewParams) (anthropic.Message, error) {
	stream := service.NewStreaming(ctx, params)
	defer stream.Close()
	var msg anthropic.Message
	for stream.Next() {
		if err := msg.Accumulate(stream.Current()); err != nil {
			return msg, err
		}
	}
	return msg, stream.Err()
}

func requiredOf(schema map[string]any) []string {
	var out []string
	list, _ := schema["required"].([]any)
	for _, v := range list {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func generateOpenAI(ctx context.Context, r request) (string, error) {
	// NewClient は環境変数を読むので、使うサービスだけを作る。
	opts := []ooption.RequestOption{
		ooption.WithHTTPClient(http.DefaultClient),
		ooption.WithBaseURL(r.baseURL),
	}
	if r.apiKey != "" {
		opts = append(opts, ooption.WithAPIKey(r.apiKey))
	}
	params := openai.ChatCompletionNewParams{Model: r.model}
	if r.system != "" {
		params.Messages = append(params.Messages, openai.SystemMessage(r.system))
	}
	for _, t := range r.turns {
		switch {
		case t.Role == Assistant:
			params.Messages = append(params.Messages, openai.AssistantMessage(t.Text))
		case len(t.Files) == 0:
			params.Messages = append(params.Messages, openai.UserMessage(t.Text))
		default:
			var parts []openai.ChatCompletionContentPartUnionParam
			for _, f := range t.Files {
				url := "data:" + f.MediaType + ";base64," + base64.StdEncoding.EncodeToString(f.Data)
				if f.MediaType == "application/pdf" {
					parts = append(parts, openai.FileContentPart(openai.ChatCompletionContentPartFileFileParam{
						FileData: openai.String(url), Filename: openai.String(f.Name),
					}))
				} else {
					parts = append(parts, openai.ImageContentPart(openai.ChatCompletionContentPartImageImageURLParam{URL: url}))
				}
			}
			params.Messages = append(params.Messages, openai.UserMessage(append(parts, openai.TextContentPart(t.Text))))
		}
	}
	for _, t := range r.tools {
		params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name:        t.Name,
			Description: openai.String(t.Description),
			Parameters:  shared.FunctionParameters(t.Schema),
		}))
	}
	if r.maxTokens > 0 {
		params.MaxCompletionTokens = openai.Int(r.maxTokens)
	}
	if r.schema != nil {
		// strict は schema の書き方を強く縛るので使わない。出力は後で schema で確かめる。
		params.ResponseFormat.OfJSONSchema = &shared.ResponseFormatJSONSchemaParam{
			JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{Name: "output", Schema: r.schema},
		}
	}
	service := openai.NewChatCompletionService(opts...)
	for range maxRounds {
		res, err := service.New(ctx, params)
		if err != nil {
			return "", err
		}
		if len(res.Choices) == 0 {
			return "", errors.New("LLM が答えを返しませんでした")
		}
		c := res.Choices[0]
		if c.Message.Refusal != "" {
			return "", fmt.Errorf("LLM が答えるのを断りました: %s", c.Message.Refusal)
		}
		switch c.FinishReason {
		case "stop":
			return c.Message.Content, nil
		case "tool_calls":
			params.Messages = append(params.Messages, c.Message.ToParam())
			for _, call := range c.Message.ToolCalls {
				output, failed := callTool(ctx, r.tools, call.Function.Name, json.RawMessage(call.Function.Arguments))
				if failed {
					output = "エラー: " + output
				}
				params.Messages = append(params.Messages, openai.ToolMessage(output, call.ID))
			}
		default:
			return "", stopped(c.FinishReason, c.FinishReason == "length")
		}
	}
	return "", errTooManyRounds
}

func generateGoogle(ctx context.Context, r request) (string, error) {
	// API キーがないと SDK が環境変数のキーを使うので、送り先を問わず断る。
	if r.apiKey == "" {
		return "", errors.New("Gemini の API には API キーが要ります")
	}
	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      r.apiKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPClient:  http.DefaultClient,
		HTTPOptions: genai.HTTPOptions{BaseURL: r.baseURL, APIVersion: "v1beta"},
	})
	if err != nil {
		return "", err
	}
	config := &genai.GenerateContentConfig{MaxOutputTokens: int32(r.maxTokens)}
	if r.system != "" {
		config.SystemInstruction = genai.NewContentFromText(r.system, genai.RoleUser)
	}
	if len(r.tools) > 0 {
		tool := &genai.Tool{}
		for _, t := range r.tools {
			tool.FunctionDeclarations = append(tool.FunctionDeclarations, &genai.FunctionDeclaration{
				Name: t.Name, Description: t.Description, ParametersJsonSchema: t.Schema,
			})
		}
		config.Tools = []*genai.Tool{tool}
	}
	if r.schema != nil {
		config.ResponseMIMEType = "application/json"
		config.ResponseJsonSchema = r.schema
	}
	var contents []*genai.Content
	for _, t := range r.turns {
		role := genai.RoleUser
		if t.Role == Assistant {
			role = genai.RoleModel
		}
		var parts []*genai.Part
		for _, f := range t.Files {
			parts = append(parts, genai.NewPartFromBytes(f.Data, f.MediaType))
		}
		contents = append(contents, genai.NewContentFromParts(append(parts, genai.NewPartFromText(t.Text)), genai.Role(role)))
	}
	for range maxRounds {
		res, err := client.Models.GenerateContent(ctx, r.model, contents, config)
		if err != nil {
			return "", err
		}
		if len(res.Candidates) == 0 {
			if f := res.PromptFeedback; f != nil && f.BlockReason != "" {
				return "", fmt.Errorf("LLM が答えるのを断りました: %s %s", f.BlockReason, f.BlockReasonMessage)
			}
			return "", errors.New("LLM が答えを返しませんでした")
		}
		if reason := res.Candidates[0].FinishReason; reason != genai.FinishReasonStop {
			return "", stopped(string(reason), reason == genai.FinishReasonMaxTokens)
		}
		calls := res.FunctionCalls()
		if len(calls) == 0 {
			return res.Text(), nil
		}
		// 考えの署名などを付けたまま返すよう、答えの内容をそのまま会話に足す。
		results := &genai.Content{Role: genai.RoleUser}
		for _, call := range calls {
			input, err := json.Marshal(call.Args)
			if err != nil {
				return "", err
			}
			output, failed := callTool(ctx, r.tools, call.Name, input)
			response := map[string]any{"error": output}
			if !failed {
				response = map[string]any{"output": json.RawMessage(output)}
			}
			results.Parts = append(results.Parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
				ID: call.ID, Name: call.Name, Response: response,
			}})
		}
		contents = append(contents, res.Candidates[0].Content, results)
	}
	return "", errTooManyRounds
}

// stopped は、LLM が出力を最後まで書かずに止まったことのエラー。
func stopped(reason string, truncated bool) error {
	if truncated {
		return fmt.Errorf("LLM の出力が上限の長さで切れました。設定の maxTokens を増やしてください(%s)", reason)
	}
	return fmt.Errorf("LLM が出力を最後まで書かずに止まりました(%s)", reason)
}

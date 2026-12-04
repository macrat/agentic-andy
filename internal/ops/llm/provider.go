package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	aoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/openai/openai-go/v3"
	ooption "github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
	"google.golang.org/genai"
)

// request は LLM への 1 回の問い合わせ。
type request struct {
	baseURL string
	// apiKey が空なら、認証の情報を送らない。
	apiKey string
	model  string
	prompt string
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
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(r.prompt))},
	}
	if r.maxTokens > 0 {
		params.MaxTokens = r.maxTokens
	}
	if r.schema != nil {
		// 構造化出力が受け付けない書き方を SDK が受け付ける形に直す。元の schema では後で確かめる。
		params.OutputConfig.Format.Schema, _ = anthropic.BetaJSONSchemaOutputFormat(r.schema).Schema.(map[string]any)
	}
	// 出力が長いと待ち時間が長くなるので、SDK が勧めるストリーミングで受ける。
	service := anthropic.NewMessageService(opts...)
	stream := service.NewStreaming(ctx, params)
	defer stream.Close()
	var msg anthropic.Message
	for stream.Next() {
		if err := msg.Accumulate(stream.Current()); err != nil {
			return "", err
		}
	}
	if err := stream.Err(); err != nil {
		return "", err
	}
	if msg.StopReason != anthropic.StopReasonEndTurn {
		return "", stopped(string(msg.StopReason), msg.StopReason == anthropic.StopReasonMaxTokens)
	}
	var text strings.Builder
	for _, b := range msg.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	return text.String(), nil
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
	params := openai.ChatCompletionNewParams{
		Model:    r.model,
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage(r.prompt)},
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
	if c.FinishReason != "stop" {
		return "", stopped(c.FinishReason, c.FinishReason == "length")
	}
	return c.Message.Content, nil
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
	if r.schema != nil {
		config.ResponseMIMEType = "application/json"
		config.ResponseJsonSchema = r.schema
	}
	res, err := client.Models.GenerateContent(ctx, r.model, genai.Text(r.prompt), config)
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
	return res.Text(), nil
}

// stopped は、LLM が出力を最後まで書かずに止まったことのエラー。
func stopped(reason string, truncated bool) error {
	if truncated {
		return fmt.Errorf("LLM の出力が上限の長さで切れました。設定の maxTokens を増やしてください(%s)", reason)
	}
	return fmt.Errorf("LLM が出力を最後まで書かずに止まりました(%s)", reason)
}

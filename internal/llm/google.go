package llm

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/genai"
)

type googleClient struct {
	client *genai.Client
}

func newGoogle(baseURL, apiKey string, httpClient *http.Client) (*googleClient, error) {
	attempts := int32(1 + maxRetries)
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:     apiKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL:      baseURL,
			RetryOptions: &genai.HTTPRetryOptions{Attempts: &attempts},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("Google のクライアントを作れません: %w", err)
	}
	return &googleClient{client: client}, nil
}

func (c *googleClient) Chat(ctx context.Context, req Request) (*Response, error) {
	if err := checkMessages(req.Messages); err != nil {
		return nil, err
	}
	contents, err := googleContents(req.Messages)
	if err != nil {
		return nil, err
	}
	config := &genai.GenerateContentConfig{}
	if req.System != "" {
		config.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: req.System}}}
	}
	// Gemini は会話の中の呼び出しにツールの定義を求めず、JSON の答えとツールを一緒に使えないモデルがあるので、呼ばせないときは渡さない。
	if len(req.Tools) > 0 && !req.NoToolCalls {
		tool := &genai.Tool{}
		for _, t := range req.Tools {
			tool.FunctionDeclarations = append(tool.FunctionDeclarations, &genai.FunctionDeclaration{
				Name:                 t.Name,
				Description:          t.Description,
				ParametersJsonSchema: toolSchema(t),
			})
		}
		config.Tools = []*genai.Tool{tool}
	}
	if req.JSONSchema != nil {
		config.ResponseMIMEType = "application/json"
		config.ResponseJsonSchema = req.JSONSchema
	}
	if req.MaxTokens > 0 {
		config.MaxOutputTokens = int32(req.MaxTokens)
	}

	res, err := c.client.Models.GenerateContent(ctx, req.Model, contents, config)
	if err != nil {
		return nil, err
	}
	if len(res.Candidates) == 0 || res.Candidates[0].Content == nil {
		if res.PromptFeedback != nil && res.PromptFeedback.BlockReason != "" {
			return nil, fmt.Errorf("LLM が答えるのを断りました: %s", res.PromptFeedback.BlockReason)
		}
		return nil, fmt.Errorf("LLM の答えに候補がありません")
	}
	out := &Response{}
	var text strings.Builder
	for _, p := range res.Candidates[0].Content.Parts {
		switch {
		case p.FunctionCall != nil:
			args, err := json.Marshal(p.FunctionCall.Args)
			if err != nil {
				return nil, err
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{
				ID:   joinGoogleCallID(p.FunctionCall.ID, p.ThoughtSignature),
				Name: p.FunctionCall.Name,
				Args: argsJSON(args),
			})
		case p.Thought:
			// 考えている途中の文は答えに入れない。
		default:
			text.WriteString(p.Text)
		}
	}
	out.Text = text.String()
	return out, nil
}

// googleContents は会話を Google の形にする。
// tool の発言は user の発言の中の functionResponse にし、同じ役割の発言が続いたら 1 つにまとめる
// (並べて呼んだツールの答えは 1 つの発言に入れる決まりがある)。
func googleContents(msgs []Message) ([]*genai.Content, error) {
	var out []*genai.Content
	for i, m := range msgs {
		role := genai.RoleUser
		var parts []*genai.Part
		switch m.Role {
		case "assistant":
			role = genai.RoleModel
			if m.Text != "" {
				parts = append(parts, &genai.Part{Text: m.Text})
			}
			for _, tc := range m.ToolCalls {
				var args map[string]any
				if err := json.Unmarshal(argsJSON(tc.Args), &args); err != nil {
					return nil, fmt.Errorf("%d 番目の発言: ツール %s の引数が JSON の object ではありません: %w", i, tc.Name, err)
				}
				id, sig := splitGoogleCallID(tc.ID)
				parts = append(parts, &genai.Part{
					FunctionCall:     &genai.FunctionCall{ID: id, Name: tc.Name, Args: args},
					ThoughtSignature: sig,
				})
			}
		case "tool":
			if m.ToolName == "" {
				return nil, fmt.Errorf("%d 番目の発言: Google には tool の発言の ToolName が必要です", i)
			}
			id, _ := splitGoogleCallID(m.ToolCallID)
			parts = append(parts, &genai.Part{FunctionResponse: &genai.FunctionResponse{
				ID:       id,
				Name:     m.ToolName,
				Response: map[string]any{"output": m.Text},
			}})
		default:
			if m.Text != "" {
				parts = append(parts, &genai.Part{Text: m.Text})
			}
			for _, img := range m.Images {
				parts = append(parts, &genai.Part{InlineData: &genai.Blob{MIMEType: img.MIME, Data: img.Data}})
			}
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, parts...)
			continue
		}
		out = append(out, &genai.Content{Role: role, Parts: parts})
	}
	return out, nil
}

// Gemini はツールを呼ぶとき、考えた内容の署名 (thought signature) を付けてくる。
// 次に会話を送るとき、その署名を同じ呼び出しに付けて返さないとエラーになる。
// ToolCall には署名を入れる所がないので、ID の後ろに "|" と署名の base64 を付けて持ち回る。
// Gemini が ID を付けなかった呼び出しには、こちらで googleIDPrefix から始まる ID を付け、送り返すときに外す。
const googleIDPrefix = "gemini-"

func joinGoogleCallID(id string, sig []byte) string {
	if id == "" {
		b := make([]byte, 8)
		rand.Read(b)
		id = fmt.Sprintf("%s%x", googleIDPrefix, b)
	}
	if len(sig) > 0 {
		id += "|" + base64.RawURLEncoding.EncodeToString(sig)
	}
	return id
}

func splitGoogleCallID(s string) (id string, sig []byte) {
	id = s
	if i := strings.LastIndexByte(s, '|'); i >= 0 {
		if b, err := base64.RawURLEncoding.DecodeString(s[i+1:]); err == nil {
			id, sig = s[:i], b
		}
	}
	if strings.HasPrefix(id, googleIDPrefix) {
		id = ""
	}
	return id, sig
}

// notText は、generateContent に対応していても文章を返さない Gemini のモデルの名前に含まれる語(音声や画像を作るもの)。
var notText = []string{"tts", "image", "native-audio", "embedding"}

// Models は、文章を作れる(generateContent に対応する)モデルの名前を返す。
func (c *googleClient) Models(ctx context.Context) ([]string, error) {
	var names []string
	for m, err := range c.client.Models.All(ctx) {
		if err != nil {
			return nil, err
		}
		if slices.Contains(m.SupportedActions, "generateContent") && !slices.ContainsFunc(notText, func(w string) bool { return strings.Contains(m.Name, w) }) {
			names = append(names, strings.TrimPrefix(m.Name, "models/"))
		}
	}
	return names, nil
}

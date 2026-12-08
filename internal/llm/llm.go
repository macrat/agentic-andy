// Package llm は、OpenAI・Anthropic・Google・OpenAI 互換サーバーの LLM を同じ形で呼ぶ。
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Image は会話に添える画像。MIME は image/png か image/jpeg。
type Image struct {
	MIME string
	Data []byte
}

// ToolCall はモデルが求めたツールの呼び出し。Args は引数の JSON。
type ToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

// Message は会話の 1 つの発言。
type Message struct {
	Role       string // "user" | "assistant" | "tool"
	Text       string
	Images     []Image    // user のときだけ使う
	ToolCalls  []ToolCall // assistant のときに使う
	ToolCallID string     // tool のとき、どの呼び出しへの答えか
	ToolName   string     // tool のとき、ツールの名前 (Google が必要とする)
}

// Tool はモデルに使わせるツール。Schema は引数 (object) の JSON Schema。
type Tool struct {
	Name, Description string
	Schema            map[string]any
}

type Request struct {
	Model    string
	System   string
	Messages []Message
	Tools    []Tool
	// NoToolCalls なら、Tools は会話の中のツールの呼び出しを読ませるためだけに渡し、新しく呼ばせない。
	NoToolCalls bool
	// JSONSchema があるときは、この形の JSON で答えさせる。答えの JSON は Response.Text に入る。
	JSONSchema map[string]any
	// MaxTokens は答えの長さの上限。0 ならプロバイダーの既定値 (Anthropic は必須なので 8192)。
	MaxTokens int
}

type Response struct {
	Text      string
	ToolCalls []ToolCall
}

type Client interface {
	Chat(ctx context.Context, req Request) (*Response, error)
	// Models は、接続先で使えるモデルの名前(Request.Model に渡すもの)を返す。
	// 接続先がモデルの一覧を返さない(一覧の API がない)ときは ErrNoModelList。
	Models(ctx context.Context) ([]string, error)
}

// ErrNoModelList は、接続先にモデルの一覧の API がないこと。つながってはいる。
var ErrNoModelList = errors.New("接続先はモデルの一覧を返しません")

// errorTexts は、エラーの返事の本文(JSON)の、エラーの文と種類を入れる項目(error.message・error.type・error.code・
// 文字列の error・detail・message)。ほかの項目(要求の URL など)は返さない。JSON でなければ空。
func errorTexts(body []byte) []string {
	var v struct {
		Error   json.RawMessage `json:"error"`
		Detail  json.RawMessage `json:"detail"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	var inner struct {
		Message json.RawMessage `json:"message"`
		Type    json.RawMessage `json:"type"`
		Code    json.RawMessage `json:"code"`
	}
	_ = json.Unmarshal(v.Error, &inner) // error がオブジェクトでなければ空のまま
	var texts []string
	for _, raw := range []json.RawMessage{v.Error, v.Detail, v.Message, inner.Message, inner.Type, inner.Code} {
		if t := messageText(raw); t != "" {
			texts = append(texts, t)
		}
	}
	return texts
}

// messageText は、エラーの文の項目の値を文にする。文字列か、文字列や {"msg": ...}・{"message": ...} の配列
// (検証のエラーを並べるサーバーの形)を受け付ける。
func messageText(raw json.RawMessage) string {
	var t string
	if json.Unmarshal(raw, &t) == nil {
		return t
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return ""
	}
	var parts []string
	for _, item := range list {
		var o struct{ Msg, Message string }
		if json.Unmarshal(item, &t) == nil {
			parts = append(parts, t)
		} else if json.Unmarshal(item, &o) == nil && o.Msg+o.Message != "" {
			parts = append(parts, o.Msg+o.Message)
		}
	}
	return strings.Join(parts, "; ")
}

// modelNotFound は、エラーの文と種類(errorTexts など)が、モデルがない・知らない・要るという内容か。
// モデルの語は model・models か、models/ で始まる名前(Google の形)。
func modelNotFound(texts []string) bool {
	t := strings.ToLower(strings.Join(texts, " "))
	model := slices.ContainsFunc(strings.Fields(t), func(w string) bool {
		w = strings.Trim(w, "\"'`()[]{},.:;")
		return w == "model" || w == "models" || strings.HasPrefix(w, "models/")
	})
	return strings.Contains(t, "model_not_found") || model && slices.ContainsFunc(
		[]string{"not found", "not_found", "does not exist", "doesn't exist", "unknown model", "no such model", "invalid model", "model is required", "model required"},
		func(w string) bool { return strings.Contains(t, w) })
}

// withoutModelList は、モデルの一覧を読めなかったとき(一覧の API がない 404・405 か、鍵に一覧を読む権限がない 403)に、
// 答えを作る API に空の要求を送って(probe)、URL のまちがいや使えない鍵と見分ける。答えを作る API があり鍵も使えるなら
// ErrNoModelList。status はエラーの HTTP のステータス(返事がなければ 0)、missing は答えを作る API がないという返事か。
func withoutModelList(listErr error, status func(error) int, probe func() error, missing func(error) bool) error {
	switch status(listErr) {
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusForbidden:
	default:
		return listErr
	}
	// 空の要求なので、API があれば要求のエラーが返る(要求のエラーは、やり直しても同じ)。
	err := probe()
	switch s := status(err); {
	case err == nil:
		return ErrNoModelList
	case s == 0: // 返事がない
		return err
	case missing(err):
		return listErr
	case s == http.StatusUnauthorized || s == http.StatusForbidden || s == http.StatusTooManyRequests || s >= 500:
		// 鍵が違う・使えない・混んでいる・相手が動いていないときは、つながっているとはいえない。
		return err
	}
	return ErrNoModelList
}

// New に渡せるプロバイダーの名前。
const (
	ProviderOpenAI           = "openai"
	ProviderAnthropic        = "anthropic"
	ProviderGoogle           = "google"
	ProviderOpenAICompatible = "openai-compatible"
)

// Providers は New に渡せるプロバイダーの名前の一覧。
var Providers = []string{ProviderOpenAI, ProviderAnthropic, ProviderGoogle, ProviderOpenAICompatible}

// maxRetries は、混んでいる(429)ときやサーバーのエラー(5xx)のときにやり直す回数。
const maxRetries = 2

// New はプロバイダーのクライアントを作る。
// baseURL は openai-compatible では必須、ほかは空なら公式の URL を使う。httpClient が nil なら既定のものを使う。
func New(provider, baseURL, apiKey string, httpClient *http.Client) (Client, error) {
	c, err := newClient(provider, baseURL, apiKey, httpClient)
	if err != nil || apiKey == "" {
		return c, err
	}
	return hideKey{c, apiKey}, nil
}

// hideKey は、接続先がエラーの文に API キーを入れて返しても、キーを伏せる(エラーは実行の記録や画面に出るため)。
type hideKey struct {
	Client
	key string
}

func (h hideKey) Chat(ctx context.Context, req Request) (*Response, error) {
	res, err := h.Client.Chat(ctx, req)
	return res, h.hide(err)
}

func (h hideKey) Models(ctx context.Context) ([]string, error) {
	names, err := h.Client.Models(ctx)
	return names, h.hide(err)
}

// minHiddenKey は、エラーの中で隠す API キーの短さの下限。ローカルの LLM に入れる "ollama" や "x" のような
// ダミーのキーは、ふつうの言葉と同じなので隠さない(隠すと、エラーの文が読めなくなる)。
const minHiddenKey = 8

func (h hideKey) hide(err error) error {
	if err == nil || len(h.key) < minHiddenKey || !strings.Contains(err.Error(), h.key) {
		return err
	}
	return keyHidden{err, strings.ReplaceAll(err.Error(), h.key, "(API キー)")}
}

type keyHidden struct {
	err error
	msg string
}

func (e keyHidden) Error() string { return e.msg }
func (e keyHidden) Unwrap() error { return e.err }

func newClient(provider, baseURL, apiKey string, httpClient *http.Client) (Client, error) {
	switch provider {
	case ProviderOpenAI:
		return newOpenAI(baseURL, apiKey, httpClient, false), nil
	case ProviderOpenAICompatible:
		if baseURL == "" {
			return nil, fmt.Errorf("openai-compatible にはベース URL が必要です")
		}
		return newOpenAI(baseURL, apiKey, httpClient, true), nil
	case ProviderAnthropic:
		return newAnthropic(baseURL, apiKey, httpClient), nil
	case ProviderGoogle:
		c, err := newGoogle(baseURL, apiKey, httpClient)
		if err != nil {
			return nil, err // 型付きの nil を Client にしない
		}
		return c, nil
	default:
		return nil, fmt.Errorf("知らないプロバイダーです: %q (使えるもの: %s)", provider, strings.Join(Providers, ", "))
	}
}

// checkMessages は、どのプロバイダーでも送れない会話をはじく。
func checkMessages(msgs []Message) error {
	for i, m := range msgs {
		switch m.Role {
		case "user":
		case "assistant":
			if len(m.Images) > 0 {
				return fmt.Errorf("%d 番目の発言: 画像は user の発言にだけ付けられます", i)
			}
		case "tool":
			if m.ToolCallID == "" {
				return fmt.Errorf("%d 番目の発言: tool の発言に ToolCallID がありません", i)
			}
			if len(m.Images) > 0 {
				return fmt.Errorf("%d 番目の発言: 画像は user の発言にだけ付けられます", i)
			}
		default:
			return fmt.Errorf("%d 番目の発言: 知らない役割です: %q", i, m.Role)
		}
	}
	return nil
}

// argsJSON は送るためのツール引数。空なら {} にする。
func argsJSON(args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return json.RawMessage("{}")
	}
	return args
}

// parseArgs はモデルが返した引数の文字列を JSON にする。
// JSON として読めないときは、その文字列を JSON の文字列にして返す。
// こうすると呼ぶ側の引数の検査でエラーになり、モデルに直させられる。
func parseArgs(s string) json.RawMessage {
	if strings.TrimSpace(s) == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(s)
	return b
}

// toolSchema はツールの引数の JSON Schema。無ければ引数なしの object にする。
func toolSchema(t Tool) map[string]any {
	if t.Schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	return t.Schema
}

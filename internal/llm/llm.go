// Package llm は、設定 llm の接続先の LLM に問い合わせる。シナリオの操作 llm と、
// ツールを使って会話に答えるエージェント(コーディネーターと調査係)が使う。
//
// API キーは設定した接続先のオリジンで保管庫から引き、その接続先にだけ送る。SDK が環境変数から読むものは使わない。
package llm

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/macrat/agentic-andy/internal/op"
	"github.com/macrat/agentic-andy/internal/schema"
)

// Section は設定の節の名前。
const Section = "llm"

// Settings は設定の節 llm のうち、LLM の接続先。
type Settings struct {
	// Model は、モデルを省いたときに使う `プロバイダ/モデル名`。
	Model string `json:"model"`
	// Providers は `プロバイダ/モデル名` のプロバイダ。
	Providers map[string]Provider `json:"providers"`
}

// Provider は LLM の接続先。
type Provider struct {
	// Type は API の種類。openai は Chat Completions で、OpenAI 互換のサーバー(Ollama など)にも使う。
	Type string `json:"type"`
	// BaseURL は SDK のベース URL。省くと種類ごとの公式の接続先。
	BaseURL string `json:"baseURL"`
	// MaxTokens は出力の上限。省くと Anthropic は 16384、ほかは API の既定値。
	MaxTokens int64 `json:"maxTokens"`
	// APIKey は API キーの秘密情報。BaseURL のオリジンで引く。省くと送らない。
	APIKey op.Value `json:"apiKey,omitzero"`
}

// ModelID は `プロバイダ/モデル名` の JSON Schema。
var ModelID = map[string]any{"type": "string", "pattern": "^[a-z0-9-]+/.+$"}

// BaseURL は接続先の URL の JSON Schema。
var BaseURL = map[string]any{"type": "string", "pattern": "^https?://"}

// SettingsProperties は設定の節 llm のうち、Settings のプロパティの JSON Schema。
var SettingsProperties = map[string]any{
	"model": ModelID,
	"providers": map[string]any{
		"type":          "object",
		"propertyNames": map[string]any{"pattern": "^[a-z0-9-]+$"},
		"additionalProperties": map[string]any{
			"type": "object", "additionalProperties": false, "required": []any{"type"},
			"properties": map[string]any{
				"type":      map[string]any{"enum": slices.Sorted(maps.Keys(apis))},
				"baseURL":   BaseURL,
				"maxTokens": map[string]any{"type": "integer", "minimum": 1},
				"apiKey":    op.SecretSchema,
			},
		},
	},
}

// Role は会話の発言者。
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
)

// Turn は会話の 1 つの発言。Files は user の発言に添えるファイル。
type Turn struct {
	Role  Role
	Text  string
	Files []File
}

// File は LLM に直接見せるファイル(PDF か画像)。
type File struct {
	Name string
	// MediaType は application/pdf・image/png・image/jpeg・image/gif・image/webp のどれか。
	MediaType string
	Data      []byte
}

// MaxFileSize は LLM に直接見せる 1 つのファイルの大きさの上限。どの API も受け付ける大きさにとどめる。
const MaxFileSize = 20 << 20

// mediaTypes は LLM に直接見せられるファイルの拡張子ごとの種類。
var mediaTypes = map[string]string{
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp",
}

// NewFile は、名前の拡張子で種類を決めて LLM に見せるファイルを作る。PDF と画像だけを受け付ける。
func NewFile(name string, data []byte) (File, error) {
	mt, ok := mediaTypes[strings.ToLower(filepath.Ext(name))]
	if !ok {
		return File{}, fmt.Errorf("%s: LLM に直接見せられるのは PDF と画像(PNG・JPEG・GIF・WebP)だけです", name)
	}
	if len(data) > MaxFileSize {
		return File{}, fmt.Errorf("%s: LLM に直接見せられるファイルは %d MB まで", name, MaxFileSize>>20)
	}
	return File{Name: name, MediaType: mt, Data: data}, nil
}

// Request は LLM への問い合わせ。
type Request struct {
	System string
	// Turns は会話。同じ発言者が続く発言はつなぎ、assistant から始まるなら前に user の発言を足す。
	Turns []Turn
	// Tools があれば、LLM が呼んだツールを動かして結果を返すことを、LLM がツールを呼ばずに答えるまで繰り返す。
	Tools []Tool
	// Schema があれば、それに合う JSON を出させる。確かめるのは呼んだ側。
	Schema map[string]any
}

// Generate は、env の設定 llm のモデル id(`プロバイダ/モデル名`。空なら既定のモデル)に問い合わせ、答えの文を返す。
// API キーは env で引くので、エラーから伏せるのは env.Redact で行う。
func Generate(ctx context.Context, env *op.Env, id string, req Request) (string, error) {
	settings, err := op.Settings[Settings](env, Section)
	if err != nil {
		return "", err
	}
	if id == "" {
		id = settings.Model
	}
	name, model, ok := strings.Cut(id, "/")
	if !ok {
		return "", errors.New("model を書くか、設定 llm の model に既定のモデルを書いてください")
	}
	p, ok := settings.Providers[name]
	if !ok {
		return "", fmt.Errorf("設定 llm の providers にプロバイダ %s がありません", name)
	}
	a := apis[p.Type]
	r := request{baseURL: p.BaseURL, model: model, maxTokens: p.MaxTokens, system: req.System, turns: normalize(req.Turns), schema: req.Schema}
	if r.baseURL == "" {
		r.baseURL = a.baseURL
	}
	if r.apiKey, err = p.APIKey.Reveal(ctx, env, r.baseURL); err != nil {
		return "", err
	}
	for _, t := range req.Tools {
		compiled, err := schema.Compile(t.Schema)
		if err != nil {
			return "", fmt.Errorf("ツール %s の入力の JSON Schema が読めません: %w", t.Name, err)
		}
		r.tools = append(r.tools, tool{t, compiled})
	}
	return a.generate(ctx, r)
}

// normalize は、会話を user から始まり user と assistant が交互に並ぶ形にする。どの API もこの形なら受け付ける。
func normalize(turns []Turn) []Turn {
	var out []Turn
	for _, t := range turns {
		if t.Role != Assistant {
			t.Role = User
		}
		if len(out) == 0 && t.Role == Assistant {
			out = append(out, Turn{Role: User, Text: "(会話の始まり)"})
		}
		if n := len(out); n > 0 && out[n-1].Role == t.Role {
			out[n-1].Text += "\n\n" + t.Text
			out[n-1].Files = append(out[n-1].Files, t.Files...)
			continue
		}
		out = append(out, t)
	}
	return out
}

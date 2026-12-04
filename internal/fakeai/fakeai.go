// Package fakeai は、結合テスト用に LLM と TypeSafe AI(Jev)の API を真似る HTTP ハンドラ。
// 同じ入力には同じ答えを返す。真似る API とベース URL は次のとおり。
//
//   - OpenAI 互換の Chat Completions: <サーバー>/v1
//   - Anthropic の Messages(ストリーミングだけ): <サーバー>
//   - Gemini の generateContent(API のバージョンは問わない): <サーバー>
//   - TypeSafe AI の System One: <サーバー>/v1
//
// System One の形は OpenRouter と DigitalOcean の API リファレンスに合わせた。
// 本物の API(api.typesafe.ai)そのものには当てて確かめていない。
package fakeai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Question は System One の質問。Type は noul・choice・score。
// Criteria は choice なら選択肢の名前から説明への対応、score なら低い順の段階の配列。
type Question struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria,omitempty"`
}

// AI は答え方。nil の関数は既定の答え方を使う。
type AI struct {
	// Generate は文章を返す。schema があれば、それに合う値を返す。
	// 既定は prompt そのものか、schema の型ごとの空の値。
	Generate func(prompt string, schema map[string]any) any
	// Decide は質問への答え。noul は true の確率、choice は選択肢の名前、score は段階の番号。
	// 既定は noul が 1、choice が最初の選択肢、score が最も高い段階。
	Decide func(state any, key string, q Question) any
	// Truncate なら、LLM の出力が上限の長さで切れたと答える。
	Truncate bool
}

// Handler は、ベース URL <サーバー>/v1 で答える HTTP ハンドラ。
func (ai AI) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", ai.chat)
	mux.HandleFunc("POST /v1/messages", ai.messages)
	mux.HandleFunc("POST /{version}/models/{action}", ai.generateContent)
	mux.HandleFunc("POST /v1/systemone", ai.systemOne)
	return mux
}

func (ai AI) chat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
		ResponseFormat *struct {
			JSONSchema *struct {
				Schema map[string]any `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if !decode(w, r, &body) {
		return
	}
	var prompt []string
	for _, m := range body.Messages {
		prompt = append(prompt, text(m.Content))
	}
	var schema map[string]any
	if f := body.ResponseFormat; f != nil && f.JSONSchema != nil {
		schema = f.JSONSchema.Schema
	}
	finish := "stop"
	if ai.Truncate {
		finish = "length"
	}
	content := ai.generate(prompt, schema)
	reply(w, map[string]any{
		"id": "fake", "object": "chat.completion", "created": 0, "model": body.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": content},
			"finish_reason": finish,
		}},
		"usage": map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
	})
}

// messages は Anthropic の Messages を、ストリーミング(SSE)で答える。
func (ai AI) messages(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
		OutputConfig *struct {
			Format *struct {
				Schema map[string]any `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if !decode(w, r, &body) {
		return
	}
	var prompt []string
	for _, m := range body.Messages {
		prompt = append(prompt, text(m.Content))
	}
	var schema map[string]any
	if c := body.OutputConfig; c != nil && c.Format != nil {
		schema = c.Format.Schema
	}
	stop := "end_turn"
	if ai.Truncate {
		stop = "max_tokens"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	usage := map[string]int{"input_tokens": 0, "output_tokens": 0}
	for _, e := range []map[string]any{
		{"type": "message_start", "message": map[string]any{
			"id": "fake", "type": "message", "role": "assistant", "model": body.Model,
			"content": []any{}, "stop_reason": nil, "usage": usage}},
		{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
		{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": ai.generate(prompt, schema)}},
		{"type": "content_block_stop", "index": 0},
		{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": usage},
		{"type": "message_stop"},
	} {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e["type"], b)
	}
}

// generateContent は Gemini の generateContent を答える。
func (ai AI) generateContent(w http.ResponseWriter, r *http.Request) {
	model, ok := strings.CutSuffix(r.PathValue("action"), ":generateContent")
	if !ok {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Contents []struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"contents"`
		GenerationConfig *struct {
			ResponseJSONSchema map[string]any `json:"responseJsonSchema"`
		} `json:"generationConfig"`
	}
	if !decode(w, r, &body) {
		return
	}
	var prompt []string
	for _, c := range body.Contents {
		for _, p := range c.Parts {
			prompt = append(prompt, p.Text)
		}
	}
	var schema map[string]any
	if c := body.GenerationConfig; c != nil {
		schema = c.ResponseJSONSchema
	}
	finish := "STOP"
	if ai.Truncate {
		finish = "MAX_TOKENS"
	}
	reply(w, map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": ai.generate(prompt, schema)}}},
			"finishReason": finish,
		}},
		"modelVersion": model,
	})
}

// generate は、メッセージを改行でつないだものを指示として、出力の文字列を作る。
// schema があるか、出力が文字列でなければ JSON にする。
func (ai AI) generate(prompt []string, schema map[string]any) string {
	generate := ai.Generate
	if generate == nil {
		generate = defaultGenerate
	}
	output := generate(strings.Join(prompt, "\n"), schema)
	if s, ok := output.(string); ok && schema == nil {
		return s
	}
	b, _ := json.Marshal(output)
	return string(b)
}

func (ai AI) systemOne(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model     string              `json:"model"`
		State     any                 `json:"state"`
		Questions map[string]Question `json:"questions"`
	}
	if !decode(w, r, &body) {
		return
	}
	decide := ai.Decide
	if decide == nil {
		decide = defaultDecide
	}
	answers := map[string]any{}
	for key, q := range body.Questions {
		answers[key] = answer(q, decide(body.State, key, q))
	}
	reply(w, map[string]any{
		"model":   body.Model,
		"answers": answers,
		"usage":   map[string]int{"input_tokens": 0, "output_tokens": 0},
	})
}

// text は、メッセージの内容のうち文字列と text の部分。ほかの部分は JSON のまま入れる。
func text(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var texts []string
	parts, _ := content.([]any)
	for _, part := range parts {
		if p, ok := part.(map[string]any); ok && p["type"] == "text" {
			texts = append(texts, fmt.Sprint(p["text"]))
		} else {
			b, _ := json.Marshal(part)
			texts = append(texts, string(b))
		}
	}
	return strings.Join(texts, "\n")
}

func defaultGenerate(prompt string, schema map[string]any) any {
	if schema == nil {
		return prompt
	}
	return example(schema)
}

func defaultDecide(_ any, _ string, q Question) any {
	switch q.Type {
	case "noul":
		return 1.0
	case "choice":
		return choices(q)[0]
	default:
		return len(levels(q)) - 1
	}
}

// answer は System One の答えの形。選んだもの以外の確率は 0。
func answer(q Question, value any) map[string]any {
	if q.Type == "noul" {
		return map[string]any{"type": "noul", "noul": value}
	}
	probabilities := map[string]float64{}
	if q.Type == "choice" {
		for _, c := range choices(q) {
			probabilities[c] = 0
		}
		probabilities[value.(string)] = 1
	} else {
		for i := range levels(q) {
			probabilities[strconv.Itoa(i)] = 0
		}
		probabilities[strconv.Itoa(value.(int))] = 1
	}
	return map[string]any{
		"type": q.Type, q.Type: value, "probabilities": probabilities, "confidence": 1,
	}
}

// choices は choice の選択肢の名前。書いた順に並べる。
func choices(q Question) []string {
	var names []string
	d := json.NewDecoder(bytes.NewReader(q.Criteria))
	d.Token() // {
	for d.More() {
		name, _ := d.Token()
		names = append(names, name.(string))
		var skip json.RawMessage
		d.Decode(&skip)
	}
	return names
}

// levels は score の段階。低い順。
func levels(q Question) []json.RawMessage {
	var levels []json.RawMessage
	json.Unmarshal(q.Criteria, &levels)
	return levels
}

// example は JSON Schema に合う、型ごとの空の値。
func example(schema map[string]any) any {
	if values, ok := schema["enum"].([]any); ok && len(values) > 0 {
		return values[0]
	}
	switch schema["type"] {
	case "object":
		value := map[string]any{}
		properties, _ := schema["properties"].(map[string]any)
		for name, s := range properties {
			s, _ := s.(map[string]any)
			value[name] = example(s)
		}
		return value
	case "array":
		return []any{}
	case "string":
		return ""
	case "number", "integer":
		return 0
	case "boolean":
		return false
	}
	return nil
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

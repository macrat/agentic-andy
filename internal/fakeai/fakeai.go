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
	"encoding/base64"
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

// Message は、API の種類によらない会話の 1 つの発言。
// Role は system・user・assistant。ツールの結果は user の発言の Results に入る。
type Message struct {
	Role    string
	Text    string
	Calls   []Call
	Results []Result
}

// Call はツールの呼び出し。
type Call struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// Result はツールの結果。ID は呼び出しの ID。
type Result struct {
	ID     string
	Output string
}

// Reply は、ツールを渡されたときの答え。Calls があればツールを呼び、なければ Text を答える。
type Reply struct {
	Text  string
	Calls []Call
}

// AI は答え方。nil の関数は既定の答え方を使う。
type AI struct {
	// Generate は文章を返す。schema があれば、それに合う値を返す。
	// 既定は prompt そのものか、schema の型ごとの空の値。
	Generate func(prompt string, schema map[string]any) any
	// Converse は、ツールを渡されたときの答え。既定は Generate の答えを文章で返す。
	// Calls の ID は省いてよい(省くと順に振る)。
	Converse func(messages []Message) Reply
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

// respond は会話への答え。ツールがなければ、発言の文章を改行でつないだものを指示として Generate に作らせる。
func (ai AI) respond(messages []Message, schema map[string]any, tools bool) Reply {
	if tools && ai.Converse != nil {
		reply := ai.Converse(messages)
		for i := range reply.Calls {
			if reply.Calls[i].ID == "" {
				reply.Calls[i].ID = fmt.Sprintf("call_%d_%d", len(messages), i)
			}
			if len(reply.Calls[i].Input) == 0 {
				reply.Calls[i].Input = json.RawMessage("{}")
			}
		}
		return reply
	}
	var prompt []string
	for _, m := range messages {
		if m.Text != "" {
			prompt = append(prompt, m.Text)
		}
	}
	return Reply{Text: ai.generate(prompt, schema)}
}

func (ai AI) chat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Role      string `json:"role"`
			Content   any    `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
		Tools          []any `json:"tools"`
		ResponseFormat *struct {
			JSONSchema *struct {
				Schema map[string]any `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if !decode(w, r, &body) {
		return
	}
	var messages []Message
	for _, m := range body.Messages {
		if m.Role == "tool" {
			result := Result{ID: m.ToolCallID, Output: text(m.Content)}
			if n := len(messages); n > 0 && messages[n-1].Role == "user" && len(messages[n-1].Results) > 0 {
				messages[n-1].Results = append(messages[n-1].Results, result)
			} else {
				messages = append(messages, Message{Role: "user", Results: []Result{result}})
			}
			continue
		}
		msg := Message{Role: m.Role, Text: text(m.Content)}
		for _, c := range m.ToolCalls {
			msg.Calls = append(msg.Calls, Call{ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(c.Function.Arguments)})
		}
		messages = append(messages, msg)
	}
	var schema map[string]any
	if f := body.ResponseFormat; f != nil && f.JSONSchema != nil {
		schema = f.JSONSchema.Schema
	}
	ans := ai.respond(messages, schema, len(body.Tools) > 0)
	finish := "stop"
	message := map[string]any{"role": "assistant", "content": ans.Text}
	if len(ans.Calls) > 0 {
		finish = "tool_calls"
		var calls []any
		for _, c := range ans.Calls {
			calls = append(calls, map[string]any{"id": c.ID, "type": "function",
				"function": map[string]any{"name": c.Name, "arguments": string(c.Input)}})
		}
		message["tool_calls"] = calls
	}
	if ai.Truncate {
		finish = "length"
	}
	reply(w, map[string]any{
		"id": "fake", "object": "chat.completion", "created": 0, "model": body.Model,
		"choices": []any{map[string]any{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
		"usage": map[string]int{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
	})
}

// messages は Anthropic の Messages を、ストリーミング(SSE)で答える。
func (ai AI) messages(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model    string `json:"model"`
		System   any    `json:"system"`
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
		Tools        []any `json:"tools"`
		OutputConfig *struct {
			Format *struct {
				Schema map[string]any `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if !decode(w, r, &body) {
		return
	}
	var messages []Message
	if body.System != nil {
		messages = append(messages, Message{Role: "system", Text: text(body.System)})
	}
	for _, m := range body.Messages {
		msg := Message{Role: m.Role}
		var texts []string
		blocks, ok := m.Content.([]any)
		if !ok {
			blocks = []any{map[string]any{"type": "text", "text": m.Content}}
		}
		for _, b := range blocks {
			b, _ := b.(map[string]any)
			switch b["type"] {
			case "tool_use":
				input, _ := json.Marshal(b["input"])
				msg.Calls = append(msg.Calls, Call{ID: fmt.Sprint(b["id"]), Name: fmt.Sprint(b["name"]), Input: input})
			case "tool_result":
				msg.Results = append(msg.Results, Result{ID: fmt.Sprint(b["tool_use_id"]), Output: text(b["content"])})
			default:
				texts = append(texts, text([]any{b}))
			}
		}
		msg.Text = strings.Join(texts, "\n")
		messages = append(messages, msg)
	}
	var schema map[string]any
	if c := body.OutputConfig; c != nil && c.Format != nil {
		schema = c.Format.Schema
	}
	ans := ai.respond(messages, schema, len(body.Tools) > 0)
	stop := "end_turn"
	usage := map[string]int{"input_tokens": 0, "output_tokens": 0}
	events := []map[string]any{{"type": "message_start", "message": map[string]any{
		"id": "fake", "type": "message", "role": "assistant", "model": body.Model,
		"content": []any{}, "stop_reason": nil, "usage": usage}}}
	block := func(start, delta map[string]any) {
		i := (len(events) - 1) / 3
		events = append(events,
			map[string]any{"type": "content_block_start", "index": i, "content_block": start},
			map[string]any{"type": "content_block_delta", "index": i, "delta": delta},
			map[string]any{"type": "content_block_stop", "index": i})
	}
	if ans.Text != "" || len(ans.Calls) == 0 {
		block(map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": ans.Text})
	}
	for _, c := range ans.Calls {
		stop = "tool_use"
		block(map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": map[string]any{}},
			map[string]any{"type": "input_json_delta", "partial_json": string(c.Input)})
	}
	if ai.Truncate {
		stop = "max_tokens"
	}
	events = append(events,
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": usage},
		map[string]any{"type": "message_stop"})
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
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
	type part struct {
		Text       string `json:"text"`
		InlineData *struct {
			MimeType string `json:"mimeType"`
			Data     string `json:"data"`
		} `json:"inlineData"`
		FunctionCall *struct {
			ID   string          `json:"id"`
			Name string          `json:"name"`
			Args json.RawMessage `json:"args"`
		} `json:"functionCall"`
		FunctionResponse *struct {
			ID       string          `json:"id"`
			Response json.RawMessage `json:"response"`
		} `json:"functionResponse"`
	}
	type content struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}
	var body struct {
		SystemInstruction *content  `json:"systemInstruction"`
		Contents          []content `json:"contents"`
		Tools             []any     `json:"tools"`
		GenerationConfig  *struct {
			ResponseJSONSchema map[string]any `json:"responseJsonSchema"`
		} `json:"generationConfig"`
	}
	if !decode(w, r, &body) {
		return
	}
	convert := func(role string, c content) Message {
		msg := Message{Role: role}
		var texts []string
		for _, p := range c.Parts {
			switch {
			case p.FunctionCall != nil:
				msg.Calls = append(msg.Calls, Call{ID: p.FunctionCall.ID, Name: p.FunctionCall.Name, Input: p.FunctionCall.Args})
			case p.FunctionResponse != nil:
				msg.Results = append(msg.Results, Result{ID: p.FunctionResponse.ID, Output: string(p.FunctionResponse.Response)})
			case p.InlineData != nil:
				texts = append(texts, attachment(p.InlineData.MimeType, p.InlineData.Data))
			default:
				texts = append(texts, p.Text)
			}
		}
		msg.Text = strings.Join(texts, "\n")
		return msg
	}
	var messages []Message
	if body.SystemInstruction != nil {
		messages = append(messages, convert("system", *body.SystemInstruction))
	}
	for _, c := range body.Contents {
		role := "user"
		if c.Role == "model" {
			role = "assistant"
		}
		messages = append(messages, convert(role, c))
	}
	var schema map[string]any
	if c := body.GenerationConfig; c != nil {
		schema = c.ResponseJSONSchema
	}
	ans := ai.respond(messages, schema, len(body.Tools) > 0)
	parts := []any{}
	if ans.Text != "" || len(ans.Calls) == 0 {
		parts = append(parts, map[string]any{"text": ans.Text})
	}
	for _, c := range ans.Calls {
		parts = append(parts, map[string]any{"functionCall": map[string]any{"id": c.ID, "name": c.Name, "args": c.Input}})
	}
	finish := "STOP"
	if ai.Truncate {
		finish = "MAX_TOKENS"
	}
	reply(w, map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"role": "model", "parts": parts},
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

// Attachment は、添えたファイル(PDF や画像)を指示の中に書くときの形。どの API で添えても同じになる。
func Attachment(mediaType string, size int) string {
	return fmt.Sprintf("[添付 %s %d バイト]", mediaType, size)
}

// attachment は、Base64 か data: URL のファイルを Attachment の形にする。
func attachment(mediaType, data string) string {
	if rest, ok := strings.CutPrefix(data, "data:"); ok {
		var encoded string
		mediaType, encoded, _ = strings.Cut(rest, ";base64,")
		data = encoded
	}
	raw, _ := base64.StdEncoding.DecodeString(data)
	return Attachment(mediaType, len(raw))
}

// text は、メッセージの内容のうち文字列と text の部分と、添えたファイル(Attachment)。ほかの部分は JSON のまま入れる。
func text(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var texts []string
	parts, _ := content.([]any)
	for _, part := range parts {
		p, _ := part.(map[string]any)
		file, _ := p["file"].(map[string]any)
		image, _ := p["image_url"].(map[string]any)
		source, _ := p["source"].(map[string]any)
		switch {
		case p["type"] == "text":
			texts = append(texts, fmt.Sprint(p["text"]))
		case p["type"] == "file" && file != nil:
			texts = append(texts, attachment("", fmt.Sprint(file["file_data"])))
		case p["type"] == "image_url" && image != nil:
			texts = append(texts, attachment("", fmt.Sprint(image["url"])))
		case (p["type"] == "document" || p["type"] == "image") && source != nil:
			texts = append(texts, attachment(fmt.Sprint(source["media_type"]), fmt.Sprint(source["data"])))
		default:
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

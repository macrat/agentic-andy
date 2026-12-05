// Package fakeai は、結合テストで使うダミーの OpenAI 互換サーバーと Jev 互換サーバー。
// 答えは前もって積んでおいたものを順に返し、受け取った要求を記録する。
package fakeai

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/macrat/agentic-andy/internal/llm"
)

// Reply は OpenAI 互換サーバーが返す 1 回分の答え。
type Reply struct {
	Text      string
	ToolCalls []llm.ToolCall
}

// OpenAI は OpenAI 互換の Chat Completions API のダミー。
// POST /v1/chat/completions と GET /v1/models に答える。
type OpenAI struct {
	mu       sync.Mutex
	queue    []Reply
	requests []json.RawMessage
	count    int
}

func NewOpenAI() *OpenAI {
	return &OpenAI{}
}

// Push は次に返す答えを積む。積んだ答えが無くなったら "OK" と答える。
func (s *OpenAI) Push(r Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, r)
}

// Requests は受け付けた /v1/chat/completions の要求の本文を、受け取った順に返す。誤りを返した要求は入らない。
func (s *OpenAI) Requests() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage(nil), s.requests...)
}

func (s *OpenAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/chat/completions":
		if r.Method != http.MethodPost {
			openAIError(w, http.StatusMethodNotAllowed, "POST で送ってください")
			return
		}
		s.chat(w, r)
	case "/v1/models":
		if r.Method != http.MethodGet {
			openAIError(w, http.StatusMethodNotAllowed, "GET で送ってください")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"id": "fake-model", "object": "model", "created": 0, "owned_by": "fakeai"},
			},
		})
	default:
		openAIError(w, http.StatusNotFound, "知らないパスです: "+r.URL.Path)
	}
}

func (s *OpenAI) chat(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		openAIError(w, http.StatusBadRequest, "本文を読めません")
		return
	}
	var req struct {
		Model    string            `json:"model"`
		Messages []json.RawMessage `json:"messages"`
		Stream   bool              `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		openAIError(w, http.StatusBadRequest, "本文が JSON として読めません: "+err.Error())
		return
	}
	switch {
	case req.Model == "":
		openAIError(w, http.StatusBadRequest, "model がありません")
		return
	case len(req.Messages) == 0:
		openAIError(w, http.StatusBadRequest, "messages がありません")
		return
	case req.Stream:
		openAIError(w, http.StatusBadRequest, "stream には対応していません")
		return
	}

	s.mu.Lock()
	s.requests = append(s.requests, json.RawMessage(body))
	reply := Reply{Text: "OK"}
	if len(s.queue) > 0 {
		reply = s.queue[0]
		s.queue = s.queue[1:]
	}
	s.count++
	n := s.count
	s.mu.Unlock()

	msg := map[string]any{"role": "assistant", "content": nil}
	if reply.Text != "" || len(reply.ToolCalls) == 0 {
		msg["content"] = reply.Text
	}
	finish := "stop"
	if len(reply.ToolCalls) > 0 {
		finish = "tool_calls"
		var calls []any
		for i, tc := range reply.ToolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("call_%d_%d", n, i)
			}
			args := string(tc.Args)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{
				"id":       id,
				"type":     "function",
				"function": map[string]any{"name": tc.Name, "arguments": args},
			})
		}
		msg["tool_calls"] = calls
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      fmt.Sprintf("chatcmpl-%d", n),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   req.Model,
		"choices": []any{
			map[string]any{"index": 0, "message": msg, "finish_reason": finish},
		},
		"usage": map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
	})
}

func openAIError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"message": msg, "type": "invalid_request_error", "param": nil, "code": nil},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

package fakeai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
)

// Jev は TypeSafe AI の Jev API (POST /v1/systemone) のダミー。
//
// 問いの種類ごとの、答えを積んでいないときの答え:
//   - noul: noul 0.5
//   - choice: criteria の最初の選択肢を確信度 1 で
//   - score: score 0
type Jev struct {
	// Key が空でなければ、Authorization: Bearer <Key> の要求だけを受け付ける。使う前に決めておく。
	Key string

	mu       sync.Mutex
	answers  map[string]map[string]any
	requests []json.RawMessage
}

func NewJev() *Jev {
	return &Jev{answers: map[string]map[string]any{}}
}

// Set は、名前が question の問いに返す答えを決める。answer はそのまま返す (type が無ければ問いの type を足す)。
func (j *Jev) Set(question string, answer map[string]any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.answers[question] = maps.Clone(answer)
}

// Requests は受け付けた /v1/systemone の要求の本文を、受け取った順に返す。エラーを返した要求は入らない。
func (j *Jev) Requests() []json.RawMessage {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]json.RawMessage(nil), j.requests...)
}

// jevIssue は 422 の答えに入れる 1 つのエラー。FastAPI と同じ形。
type jevIssue struct {
	Loc  []any  `json:"loc"`
	Msg  string `json:"msg"`
	Type string `json:"type"`
}

func (j *Jev) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/systemone" {
		writeJSON(w, http.StatusNotFound, map[string]any{"detail": "Not Found"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "Method Not Allowed"})
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" || (j.Key != "" && token != j.Key) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "API キーがないか、正しくありません"})
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "本文を読めません"})
		return
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": []jevIssue{
			{Loc: []any{"body"}, Msg: "本文が JSON の object ではありません", Type: "json_invalid"},
		}})
		return
	}
	model, questions, issues := checkJevRequest(req)
	if len(issues) > 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": issues})
		return
	}

	answers := map[string]any{}
	j.mu.Lock()
	j.requests = append(j.requests, json.RawMessage(body))
	for name, q := range questions {
		a, ok := j.answers[name]
		if ok {
			a = maps.Clone(a)
			if _, ok := a["type"]; !ok {
				a["type"] = q.Type
			}
		} else {
			a = defaultJevAnswer(q)
		}
		answers[name] = a
	}
	j.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"model":   model,
		"answers": answers,
		"usage":   map[string]any{"input_tokens": len(body) / 4, "output_tokens": 10 * len(answers)},
	})
}

// jevQuestion は 1 つの問い。Choices は choice の選択肢の名前を書かれた順に、Levels は score の段階ごとの説明。
type jevQuestion struct {
	Type    string
	Choices []string
	Levels  []string
}

// checkJevRequest は要求を確かめ、エラーがあれば全部集めて返す。
func checkJevRequest(req map[string]json.RawMessage) (string, map[string]jevQuestion, []jevIssue) {
	var issues []jevIssue
	add := func(msg, typ string, loc ...any) {
		issues = append(issues, jevIssue{Loc: append([]any{"body"}, loc...), Msg: msg, Type: typ})
	}

	var model string
	if raw, ok := req["model"]; !ok {
		add("Field required", "missing", "model")
	} else if json.Unmarshal(raw, &model) != nil || model == "" {
		add("model は空でない文字列にしてください", "string_type", "model")
	}
	if raw, ok := req["state"]; !ok || string(raw) == "null" {
		add("Field required", "missing", "state")
	}

	questions := map[string]jevQuestion{}
	raw, ok := req["questions"]
	if !ok {
		add("Field required", "missing", "questions")
		return model, nil, issues
	}
	var rawQuestions map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawQuestions); err != nil || rawQuestions == nil {
		add("questions は問いの名前から問いへの object にしてください", "dict_type", "questions")
		return model, nil, issues
	}
	if len(rawQuestions) == 0 {
		add("問いが 1 つもありません", "too_short", "questions")
	}
	for name, rq := range rawQuestions {
		var q jevQuestion
		if json.Unmarshal(rq["type"], &q.Type) != nil {
			add("Field required", "missing", "questions", name, "type")
			continue
		}
		switch q.Type {
		case "noul":
		case "choice":
			q.Choices = choiceNames(rq["criteria"])
			if len(q.Choices) == 0 {
				add("choice の criteria は、選択肢の名前から説明への object にしてください", "dict_type", "questions", name, "criteria")
				continue
			}
		case "score":
			if json.Unmarshal(rq["criteria"], &q.Levels) != nil || len(q.Levels) == 0 || len(q.Levels) > 10 {
				add("score の criteria は、段階ごとの説明を 1 から 10 個並べた配列にしてください", "list_type", "questions", name, "criteria")
				continue
			}
		default:
			add(fmt.Sprintf("type は noul, choice, score のどれかにしてください: %q", q.Type), "literal_error", "questions", name, "type")
			continue
		}
		questions[name] = q
	}
	return model, questions, issues
}

func defaultJevAnswer(q jevQuestion) map[string]any {
	switch q.Type {
	case "choice":
		names := q.Choices
		probs := map[string]any{}
		for _, name := range names {
			probs[name] = 0.0
		}
		probs[names[0]] = 1.0
		return map[string]any{"type": "choice", "choice": names[0], "confidence": 1.0, "probabilities": probs}
	case "score":
		return map[string]any{
			"type":          "score",
			"score":         0,
			"confidence":    1.0,
			"legend":        q.Levels[0],
			"probabilities": map[string]any{"0": 1.0},
		}
	default:
		return map[string]any{"type": "noul", "noul": 0.5}
	}
}

// choiceNames は choice の criteria (選択肢の名前から説明への object) の名前を、書かれた順に返す。
// 形が違えば nil を返す。
func choiceNames(raw json.RawMessage) []string {
	var criteria map[string]string
	if json.Unmarshal(raw, &criteria) != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.Token() // {
	var names []string
	for dec.More() {
		key, _ := dec.Token()
		var desc string
		dec.Decode(&desc)
		names = append(names, key.(string))
	}
	return names
}

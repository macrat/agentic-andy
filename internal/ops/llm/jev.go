package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"

	"github.com/hashicorp/go-retryablehttp"
)

// jevClient は TypeSafe AI の System One API を呼ぶ。混んでいる(429)ときやサーバーの誤り(5xx)は、待って 2 回までやり直す。
var jevClient = func() *http.Client {
	c := retryablehttp.NewClient()
	c.HTTPClient = http.DefaultClient
	c.RetryMax = 2
	c.Logger = nil
	// やり直しても誤りが続いたら、最後の答えの状態と本文をエラーに入れられるよう、そのまま返させる。
	c.ErrorHandler = retryablehttp.PassthroughErrorHandler
	return c.StandardClient()
}()

// maxJevResponse は読む答えの大きさの上限。
const maxJevResponse = 10 << 20

// decide は System One に state を判定させ、questions のキーごとの答えを返す。
// 問いの boolean は API の noul に、答えの noul は { type: "boolean", probability } に置き換える。
// ほかの答えは API が返したまま返す。
func decide(ctx context.Context, baseURL, apiKey, model string, state any, questions map[string]any) (map[string]any, error) {
	asked := map[string]any{}
	for key, q := range questions {
		q := q.(map[string]any)
		if q["type"] == "boolean" {
			q = maps.Clone(q)
			q["type"] = "noul"
		}
		asked[key] = q
	}
	body, err := json.Marshal(map[string]any{"model": model, "state": state, "questions": asked})
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(baseURL, "systemone")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	res, err := jevClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxJevResponse))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Jev が %s を返しました: %s", res.Status, bytes.TrimSpace(raw))
	}
	var reply struct {
		Answers map[string]map[string]any `json:"answers"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("Jev の答えが読めません: %w", err)
	}
	answers := map[string]any{}
	for key := range questions {
		a, ok := reply.Answers[key]
		if !ok {
			return nil, fmt.Errorf("Jev が問い %s に答えませんでした", key)
		}
		if a["type"] == "noul" {
			a = map[string]any{"type": "boolean", "probability": a["noul"]}
		}
		answers[key] = a
	}
	return answers, nil
}

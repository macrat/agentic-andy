package llm

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/macrat/agentic-andy/internal/fakeai"
)

func agent(t *testing.T, p Provider, keys map[string]string) Agent {
	t.Helper()
	e := env(t, with(p), keys)
	return Agent{Settings: e.Settings, Secrets: e.Secrets}
}

var addTool = Tool{
	Name:        "add",
	Description: "a と b を足す",
	Schema: map[string]any{
		"type": "object", "additionalProperties": false, "required": []any{"a", "b"},
		"properties": map[string]any{"a": map[string]any{"type": "number"}, "b": map[string]any{"type": "number"}},
	},
	Run: func(_ context.Context, input json.RawMessage) (any, error) {
		var v struct{ A, B float64 }
		err := json.Unmarshal(input, &v)
		return map[string]any{"sum": v.A + v.B}, err
	},
}

// LLM が入力を誤ったらエラーを返して直させ、結果を受けて答えるまでを、API の種類ごとに確かめる。
func TestAgentCallsToolsUntilAnswer(t *testing.T) {
	t.Parallel()
	var seen [][]fakeai.Message
	s := serve(t, fakeai.AI{Converse: func(messages []fakeai.Message) fakeai.Reply {
		seen = append(seen, messages)
		last := messages[len(messages)-1]
		switch len(seen) % 3 {
		case 1:
			return fakeai.Reply{Text: "足します", Calls: []fakeai.Call{{Name: "add", Input: json.RawMessage(`{"a":"1","b":2}`)}}}
		case 2:
			return fakeai.Reply{Calls: []fakeai.Call{{Name: "add", Input: json.RawMessage(`{"a":1,"b":2}`)}}}
		}
		return fakeai.Reply{Text: "答え " + last.Results[0].Output}
	}})
	for name, p := range providers(s) {
		t.Run(name, func(t *testing.T) {
			seen = nil
			a := agent(t, p.provider, map[string]string{s.URL: "k"})
			got, err := a.Run(context.Background(), "計算係", []Turn{
				{Role: Assistant, Text: "お知らせ"}, {Role: User, Text: "1+2"}, {Role: User, Text: "は?"},
			}, []Tool{addTool})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, `"sum":3`) {
				t.Errorf("got %q", got)
			}
			if len(seen) != 3 {
				t.Fatalf("呼ばれた回数 %d", len(seen))
			}
			first := seen[0]
			var roles []string
			for _, m := range first {
				roles = append(roles, m.Role)
			}
			if want := []string{"system", "user", "assistant", "user"}; !reflect.DeepEqual(roles, want) {
				t.Errorf("roles = %v", roles)
			}
			if first[0].Text != "計算係" || first[3].Text != "1+2\n\nは?" {
				t.Errorf("first = %+v", first)
			}
			second := seen[1]
			results := second[len(second)-1].Results
			if len(results) != 1 || !strings.Contains(results[0].Output, "入力が schema に合いません") {
				t.Errorf("results = %+v", results)
			}
			if calls := second[len(second)-2].Calls; len(calls) != 1 || calls[0].ID != results[0].ID {
				t.Errorf("calls = %+v", calls)
			}
		})
	}
}

func TestAgentUnknownToolAndRoundLimit(t *testing.T) {
	t.Parallel()
	var outputs []string
	s := serve(t, fakeai.AI{Converse: func(messages []fakeai.Message) fakeai.Reply {
		if r := messages[len(messages)-1].Results; len(r) > 0 {
			outputs = append(outputs, r[0].Output)
		}
		return fakeai.Reply{Calls: []fakeai.Call{{Name: "nothing"}}}
	}})
	a := agent(t, Provider{Type: "openai", BaseURL: s.URL + "/v1"}, nil)
	_, err := a.Run(context.Background(), "", []Turn{{Role: User, Text: "x"}}, []Tool{addTool})
	if err != errTooManyRounds {
		t.Errorf("err = %v", err)
	}
	if len(outputs) == 0 || !strings.Contains(outputs[0], "ないツールです") {
		t.Errorf("outputs = %v", outputs)
	}
}

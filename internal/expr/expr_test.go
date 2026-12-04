package expr

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func jsonValue(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestEval(t *testing.T) {
	t.Parallel()
	scope := Scope{
		"a":    1.0,
		"item": jsonValue(t, `{"name":"x","tags":["p","q"],"n":null}`),
	}
	tests := []struct{ expr, want string }{
		{`{"$ref":"a"}`, `1`},
		{`{"$ref":"item.tags.1"}`, `"q"`},
		{`{"$ref":"item.n"}`, `null`},
		{`{"$eq":[{"x":[1]},{"x":[1]}]}`, `true`},
		{`{"$ne":[1,2]}`, `true`},
		{`{"$lt":["a","b"]}`, `true`},
		{`{"$gte":[1,2]}`, `false`},
		{`{"$and":[true,false,{"$ref":"missing"}]}`, `false`},
		{`{"$or":[false,true,{"$ref":"missing"}]}`, `true`},
		{`{"$and":[]}`, `true`},
		{`{"$not":false}`, `true`},
		{`{"$if":[true,1,{"$ref":"missing"}]}`, `1`},
		{`{"$add":[1,2,{"$ref":"a"}]}`, `4`},
		{`{"$concat":["n=",1,{"k":true}]}`, `"n=1{\"k\":true}"`},
		{`{"$join":[["a",1],", "]}`, `"a, 1"`},
		{`{"$flatten":[[1],[2,3],[]]}`, `[1,2,3]`},
		{`{"$len":"日本語"}`, `3`},
		{`{"$len":[1,2]}`, `2`},
		{`{"$at":[[1,2],5]}`, `null`},
		{`{"$at":[[1,2],1]}`, `2`},
		{`{"$urlencode":"a b/日&"}`, `"a%20b%2F%E6%97%A5%26"`},
		{`{"k":[{"$ref":"a"}]}`, `{"k":[1]}`},
	}
	for _, tt := range tests {
		e, errs := Parse(jsonValue(t, tt.expr), "", Options{})
		if errs != nil {
			t.Fatalf("%s: %v", tt.expr, errs)
		}
		got, err := e.Eval(scope)
		if err != nil {
			t.Fatalf("%s: %v", tt.expr, err)
		}
		if !reflect.DeepEqual(got, jsonValue(t, tt.want)) {
			t.Errorf("%s = %#v, want %s", tt.expr, got, tt.want)
		}
	}
}

func TestEvalErrors(t *testing.T) {
	t.Parallel()
	scope := Scope{"o": map[string]any{"k": 1.0}}
	tests := []struct{ expr, want string }{
		{`{"$ref":"x"}`, "未定義の参照です: x"},
		{`{"$ref":"o.j"}`, "o に j がありません: o.j"},
		{`{"$not":1}`, "true か false ではありません: 1"},
		{`{"$lt":[1,"a"]}`, "比べられません"},
		{`{"$at":[[1],0.5]}`, "整数ではありません"},
		{`{"$len":1}`, "文字列か配列ではありません"},
	}
	for _, tt := range tests {
		e, errs := Parse(jsonValue(t, tt.expr), "", Options{})
		if errs != nil {
			t.Fatal(errs)
		}
		_, err := e.Eval(scope)
		if err == nil || !strings.Contains(err.Error(), tt.want) || !IsError(err) {
			t.Errorf("%s: err = %v, want %q", tt.expr, err, tt.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct{ expr, path, want string }{
		{`{"$nope":1}`, "/$nope", "未知の演算子"},
		{`{"a":{"$eq":[1]}}`, "/a/$eq", "引数は 2 個"},
		{`{"$add":1}`, "/$add", "引数の配列"},
		{`{"$ref":"a..b"}`, "/$ref", "の形の文字列"},
		{`{"$ref":"a","b":1}`, "/$ref", "`$` で始まるキーは演算子だけ"},
		{`[{"$secret":"pw"}]`, "/0/$secret", "`$` で始まるキーは演算子だけ"},
	}
	for _, tt := range tests {
		_, errs := Parse(jsonValue(t, tt.expr), "", Options{})
		if len(errs) != 1 || errs[0].Path != tt.path || !strings.Contains(errs[0].Message, tt.want) {
			t.Errorf("%s: errs = %v, want %s %q", tt.expr, errs, tt.path, tt.want)
		}
	}
}

func TestSecret(t *testing.T) {
	t.Parallel()
	e, errs := Parse(jsonValue(t, `{"$secret":"pw"}`), "", Options{Secret: true})
	if errs != nil {
		t.Fatal(errs)
	}
	v, _ := e.Eval(nil)
	if v != (Secret{Name: "pw"}) {
		t.Errorf("got %#v", v)
	}
	if got := Secrets(e); !reflect.DeepEqual(got, []string{"pw"}) {
		t.Errorf("Secrets = %v", got)
	}
}

func TestRefs(t *testing.T) {
	t.Parallel()
	e, _ := Parse(jsonValue(t, `{"$if":[{"$ref":"a.b"},[{"$ref":"c"}],{"k":{"$ref":"d.0"}}]}`), "", Options{})
	got := Refs(e)
	want := map[string]bool{"a": true, "c": true, "d": true}
	if len(got) != 3 {
		t.Fatalf("Refs = %v", got)
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("Refs = %v", got)
		}
	}
}

func TestCheckPlain(t *testing.T) {
	t.Parallel()
	errs := CheckPlain(jsonValue(t, `{"type":"object","properties":{"a":{"$ref":"#/x"}}}`), "/params/p")
	if len(errs) != 1 || errs[0].Path != "/params/p/properties/a/$ref" {
		t.Errorf("errs = %v", errs)
	}
}

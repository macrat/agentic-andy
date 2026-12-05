// Package schema は JSON Schema(2020-12)で値を確かめる。
package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"

	"github.com/macrat/agentic-andy/internal/diag"
)

// Schema はコンパイル済みの JSON Schema。
type Schema struct{ s *jsonschema.Schema }

// Compile は JSON Schema を読む。外部の参照は読まない。doc は JSON にできる Go の値でよい。
func Compile(doc any) (*Schema, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if doc, err = jsonschema.UnmarshalJSON(bytes.NewReader(raw)); err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(noLoader{})
	if err := c.AddResource("mem:///schema.json", doc); err != nil {
		return nil, err
	}
	s, err := c.Compile("mem:///schema.json")
	if err != nil {
		return nil, err
	}
	return &Schema{s: s}, nil
}

// MustCompile はプログラムに書いた JSON Schema を読む。読めなければ panic する。
func MustCompile(doc any) *Schema {
	s, err := Compile(doc)
	if err != nil {
		panic(err)
	}
	return s
}

type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("外部の JSON Schema は読めません: %s", url)
}

var printer = message.NewPrinter(language.English)

// Validate は v を確かめ、誤りを path の下の位置付きで返す。
// anyOf などで複数の候補がどれも合わないときは、候補ごとの誤りをまとめずに 1 件にする。
func (s *Schema) Validate(v any, path string) diag.List {
	err := s.s.Validate(v)
	if err == nil {
		return nil
	}
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return diag.List{{Path: path, Message: err.Error()}}
	}
	var errs diag.List
	var visit func(e *jsonschema.ValidationError)
	visit = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 || isAlternative(e) {
			tokens := make([]any, len(e.InstanceLocation))
			for i, t := range e.InstanceLocation {
				tokens[i] = t
			}
			errs = append(errs, diag.Error{
				Path:    diag.Pointer(path, tokens...),
				Message: e.ErrorKind.LocalizedString(printer),
			})
			return
		}
		for _, c := range e.Causes {
			visit(c)
		}
	}
	visit(ve)
	return errs
}

func isAlternative(e *jsonschema.ValidationError) bool {
	kw := strings.Join(e.ErrorKind.KeywordPath(), "/")
	return kw == "anyOf" || kw == "oneOf"
}

// Decode は JSON を読み、スキーマに合うかを確かめる。what はエラーで呼ぶ名前。
func (s *Schema) Decode(raw []byte, what string) (any, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%sが JSON として読めません: %w", what, err)
	}
	if errs := s.Validate(v, ""); len(errs) > 0 {
		return nil, fmt.Errorf("%sが schema に合いません: %w", what, errs)
	}
	return v, nil
}

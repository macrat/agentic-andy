package llm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// errorTexts は、エラーの返事の本文(JSON)の、エラーの文の項目(文字列の error・errors・detail・message・
// error.message)と種類の項目(error.type・error.code)。ほかの項目(要求の URL など)は返さない。JSON でなければ空。
func errorTexts(body []byte) (messages, kinds []string) {
	var v struct {
		Error   json.RawMessage `json:"error"`
		Errors  json.RawMessage `json:"errors"`
		Detail  json.RawMessage `json:"detail"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(body, &v) != nil {
		return nil, nil
	}
	var inner struct {
		Message json.RawMessage `json:"message"`
		Type    json.RawMessage `json:"type"`
		Code    json.RawMessage `json:"code"`
	}
	_ = json.Unmarshal(v.Error, &inner) // error がオブジェクトでなければ空のまま
	for _, raw := range []json.RawMessage{v.Error, v.Errors, v.Detail, v.Message, inner.Message} {
		if t := messageText(raw); t != "" {
			messages = append(messages, t)
		}
	}
	for _, raw := range []json.RawMessage{inner.Type, inner.Code} {
		var t string
		if json.Unmarshal(raw, &t) == nil && t != "" {
			kinds = append(kinds, t)
		}
	}
	return messages, kinds
}

// messageText は、エラーの文の項目の値を文にする。文字列か、文字列や {"msg": ...}・{"message": ...} の配列
// (検証のエラーを並べるサーバーの形。loc があれば項目の名前を前に付ける)を受け付ける。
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
		var s string
		var o struct {
			Msg, Message string
			Loc          json.RawMessage // 検証のエラーの項目の場所(["body", "model"] や "body.model")
		}
		if json.Unmarshal(item, &s) != nil && json.Unmarshal(item, &o) == nil {
			s = o.Msg + o.Message
			if field := fieldName(o.Loc); field != "" && s != "" {
				s = field + ": " + s
			}
		}
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "; ")
}

// aboutMissingModel は、文の中で、モデルの語(model か、models/ で始まる名前。パスの一部は除く)と、ない・知らない・
// 要るという言い方が、同じ文(「. 」・「;」・改行で区切る)の近くにあるか。models だけの語は、一覧の API の名前の
// ことがあるので数えない。モデルの名前の点(llama3.2 など)では区切らない。
var aboutMissingModel = func() *regexp.Regexp {
	const (
		word   = "(?:^|[\\s\"'`(\\[{:,])(?:model\\b|models/)"
		phrase = "(?:not[ _-]?found|not exist|unknown|no such|invalid|required|missing)"
		gap    = "(?:[^;\\n.]|\\.\\S)"
	)
	return regexp.MustCompile("(?i)" + word + gap + "{0,60}?" + phrase + "|" + phrase + gap + "{0,20}?" + word)
}()

// fieldName は、検証のエラーの loc の項目の名前(配列なら最後の要素、文字列なら最後の . の後)。
func fieldName(loc json.RawMessage) string {
	var list []any
	if json.Unmarshal(loc, &list) == nil && len(list) > 0 {
		return fmt.Sprint(list[len(list)-1])
	}
	var t string
	json.Unmarshal(loc, &t)
	return t[strings.LastIndex(t, ".")+1:]
}

// statusName は、文が HTTP のステータスの名前(Bad Request など)だけか。中身のないエラーの文として扱う。
func statusName(t string) bool {
	for code := 100; code < 600; code++ {
		if name := http.StatusText(code); name != "" && strings.EqualFold(t, name) {
			return true
		}
	}
	return false
}

// modelNotFound は、エラーの返事の本文が、モデルがない・知らない・要るという内容か。
func modelNotFound(body []byte) bool {
	messages, kinds := errorTexts(body)
	if slices.Contains(kinds, "model_not_found") {
		return true
	}
	for _, m := range messages {
		if strings.Contains(strings.ToLower(m), "model_not_found") {
			return true
		}
		// Anthropic の形は、種類が not_found_error で、文が「model: モデルの名前」。
		if aboutMissingModel.MatchString(m) || slices.Contains(kinds, "not_found_error") && strings.HasPrefix(m, "model:") {
			return true
		}
	}
	return false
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

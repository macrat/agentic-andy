// Package api は、GUI・CLI・コーディネーターが使う HTTP JSON API。すべて /api の下に置く。
//
// 手元からだけ使えるように、ホスト名が手元のもののときだけ答え、書き込みは JSON の要求だけを受ける
// (ほかのサイトのページからは、事前確認なしに送れない)。
// エラーはすべて {"errors": [{"path": JSON Pointer, "message": 文}]} で返す。
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/service"
)

// LocalHosts は答えるホスト名。wails.localhost と wails は GUI の窓の中のページ。
var LocalHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "wails.localhost": true, "wails": true}

const maxBody = 10 << 20

// New は API の http.Handler を返す。
func New(s *service.Service, log *slog.Logger) http.Handler {
	h := &handler{s: s, log: log}
	mux := http.NewServeMux()
	route := func(pattern string, f func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := f(w, r); err != nil {
				h.error(w, r, err)
			}
		})
	}
	route("GET /api/schema", h.schema)
	route("GET /api/drafts", h.drafts)
	route("POST /api/drafts", h.putDraft)
	route("GET /api/drafts/{name}", h.draft)
	route("DELETE /api/drafts/{name}", h.deleteDraft)
	route("POST /api/drafts/{name}/approve", h.approve)
	route("GET /api/scenarios", h.scenarios)
	route("GET /api/scenarios/{name}", h.scenario)
	route("DELETE /api/scenarios/{name}", h.deleteScenario)
	route("POST /api/scenarios/{name}/runs", h.start)
	route("GET /api/runs", h.runs)
	route("GET /api/runs/{id}", h.run)
	route("GET /api/runs/{id}/events", h.events)
	route("POST /api/runs/{id}/resume", h.resume)
	route("POST /api/runs/{id}/cancel", h.cancel)
	route("POST /api/runs/{id}/effects", h.resolveEffect)
	route("PUT /api/secrets", h.setSecret)
	route("DELETE /api/secrets", h.deleteSecret)
	route("GET /api/settings", h.settings)
	route("PUT /api/settings", h.putSettings)
	route("GET /api/settings/schema", h.settingsSchema)
	route("/api/", func(w http.ResponseWriter, r *http.Request) error {
		return status(http.StatusNotFound, diag.List{{Message: "ない API です: " + r.Method + " " + r.URL.Path}})
	})
	return h.guard(mux)
}

type handler struct {
	s   *service.Service
	log *slog.Logger
}

func (h *handler) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hostname, _, err := net.SplitHostPort(host); err == nil {
			host = hostname
		}
		if !LocalHosts[host] {
			h.error(w, r, status(http.StatusForbidden, diag.List{{Message: "手元以外のホスト名です: " + r.Host}}))
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// 本文がなくても JSON の要求とする。ほかのサイトのページから送るには事前確認が要り、それには答えない
			if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
				h.error(w, r, status(http.StatusUnsupportedMediaType, diag.List{{Message: "要求は Content-Type: application/json で送る(本文がなくても)"}}))
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next.ServeHTTP(w, r)
	})
}

type statusError struct {
	code int
	err  error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

func status(code int, err error) error { return &statusError{code: code, err: err} }

func (h *handler) error(w http.ResponseWriter, r *http.Request, err error) {
	code := http.StatusInternalServerError
	var se *statusError
	var list diag.List
	var one diag.Error
	switch {
	case errors.As(err, &se):
		code = se.code
	case errors.Is(err, service.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, service.ErrConflict):
		code = http.StatusConflict
	case errors.As(err, &list), errors.As(err, &one):
		code = http.StatusBadRequest
	}
	if code == http.StatusInternalServerError {
		h.log.Error("API のエラー", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	writeJSON(w, code, map[string]any{"errors": diag.From(err)})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, v any) error {
	writeJSON(w, http.StatusOK, v)
	return nil
}

func noContent(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// read は本文の JSON を v に読む。
func read(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return diag.List{{Message: "本文が読めません: " + err.Error()}}
	}
	return nil
}

func (h *handler) schema(w http.ResponseWriter, r *http.Request) error {
	return ok(w, h.s.Schema())
}

func (h *handler) drafts(w http.ResponseWriter, r *http.Request) error {
	list, err := h.s.Drafts(r.Context())
	if err != nil {
		return err
	}
	return ok(w, list)
}

func (h *handler) putDraft(w http.ResponseWriter, r *http.Request) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return status(http.StatusRequestEntityTooLarge, err)
	}
	d, err := h.s.PutDraft(r.Context(), raw)
	if err != nil {
		return err
	}
	return ok(w, d)
}

func (h *handler) draft(w http.ResponseWriter, r *http.Request) error {
	d, err := h.s.Draft(r.Context(), r.PathValue("name"))
	if err != nil {
		return notFound(err, "下書き %s がありません", r.PathValue("name"))
	}
	return ok(w, d)
}

func (h *handler) deleteDraft(w http.ResponseWriter, r *http.Request) error {
	if err := h.s.DeleteDraft(r.Context(), r.PathValue("name")); err != nil {
		return notFound(err, "下書き %s がありません", r.PathValue("name"))
	}
	return noContent(w)
}

func (h *handler) approve(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Version string `json:"version"`
	}
	if err := read(r, &body); err != nil {
		return err
	}
	if err := h.s.Approve(r.Context(), r.PathValue("name"), body.Version); err != nil {
		return notFound(err, "下書き %s がありません", r.PathValue("name"))
	}
	return noContent(w)
}

func (h *handler) scenarios(w http.ResponseWriter, r *http.Request) error {
	list, err := h.s.Scenarios(r.Context())
	if err != nil {
		return err
	}
	return ok(w, list)
}

func (h *handler) scenario(w http.ResponseWriter, r *http.Request) error {
	d, err := h.s.Scenario(r.Context(), r.PathValue("name"))
	if err != nil {
		return notFound(err, "シナリオ %s がありません", r.PathValue("name"))
	}
	return ok(w, d)
}

func (h *handler) deleteScenario(w http.ResponseWriter, r *http.Request) error {
	if err := h.s.DeleteScenario(r.Context(), r.PathValue("name")); err != nil {
		return notFound(err, "シナリオ %s がありません", r.PathValue("name"))
	}
	return noContent(w)
}

func (h *handler) start(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Params map[string]any `json:"params"`
	}
	if r.ContentLength != 0 {
		if err := read(r, &body); err != nil {
			return err
		}
	}
	id, err := h.s.Start(r.Context(), r.PathValue("name"), body.Params)
	if err != nil {
		var list diag.List
		if errors.As(err, &list) {
			// 引数の誤りの位置は、本文の params の中
			for i := range list {
				list[i].Path = "/params" + list[i].Path
			}
			return list
		}
		return notFound(err, "シナリオ %s がありません", r.PathValue("name"))
	}
	return ok(w, map[string]string{"id": id})
}

func (h *handler) runs(w http.ResponseWriter, r *http.Request) error {
	list, err := h.s.Runs(r.Context())
	if err != nil {
		return err
	}
	return ok(w, list)
}

func (h *handler) run(w http.ResponseWriter, r *http.Request) error {
	d, err := h.s.Run(r.Context(), r.PathValue("id"))
	if err != nil {
		return notFound(err, "実行 %s がありません", r.PathValue("id"))
	}
	return ok(w, d)
}

// events は実行の経過を Server-Sent Events で送る。始めにこれまでの経過を送り、そのあと新しい経過を送る。
// 各イベントの id は通し番号で、つなぎ直すときの Last-Event-ID から続ける。
func (h *handler) events(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := h.s.Run(r.Context(), id); err != nil {
		return notFound(err, "実行 %s がありません", id)
	}
	flusher, isFlusher := w.(http.Flusher)
	if !isFlusher {
		return fmt.Errorf("この接続では経過を送れません")
	}
	last, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	updates, cancel := h.s.Subscribe(id)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	send := func(seq int64, body json.RawMessage) {
		if seq <= last {
			return
		}
		last = seq
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", seq, body)
	}
	catchUp := func() error {
		past, err := h.s.Events(r.Context(), id, last)
		for _, e := range past {
			send(e.Seq, e.Body)
		}
		flusher.Flush()
		return err
	}
	if err := catchUp(); err != nil {
		return nil
	}
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case e := <-updates:
			if e.Seq != last+1 {
				// 取りこぼしたかもしれないので、保存したものから取り直す
				if err := catchUp(); err != nil {
					return nil
				}
			}
			send(e.Seq, e.Body)
			flusher.Flush()
		case <-heartbeat.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

func (h *handler) resume(w http.ResponseWriter, r *http.Request) error {
	if err := h.s.Resume(r.Context(), r.PathValue("id")); err != nil {
		return notFound(err, "実行 %s がありません", r.PathValue("id"))
	}
	return noContent(w)
}

func (h *handler) cancel(w http.ResponseWriter, r *http.Request) error {
	if err := h.s.Cancel(r.Context(), r.PathValue("id")); err != nil {
		return notFound(err, "実行 %s がありません", r.PathValue("id"))
	}
	return noContent(w)
}

func (h *handler) resolveEffect(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Key  string `json:"key"`
		Done *bool  `json:"done"`
	}
	if err := read(r, &body); err != nil {
		return err
	}
	if body.Done == nil {
		return diag.List{{Path: "/done", Message: "動いたなら true、動いていないなら false"}}
	}
	if err := h.s.ResolveEffect(r.Context(), r.PathValue("id"), body.Key, *body.Done); err != nil {
		return notFound(err, "実行 %s がありません", r.PathValue("id"))
	}
	return noContent(w)
}

type secretBody struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

func (h *handler) setSecret(w http.ResponseWriter, r *http.Request) error {
	var body secretBody
	if err := read(r, &body); err != nil {
		return err
	}
	var errs diag.List
	if body.Name == "" {
		errs.Add("/name", "名前が要る")
	}
	if body.Value == "" {
		errs.Add("/value", "値が要る")
	}
	if len(errs) > 0 {
		return errs
	}
	if err := h.s.SetSecret(r.Context(), body.Origin, body.Name, body.Value); err != nil {
		return err
	}
	return noContent(w)
}

func (h *handler) deleteSecret(w http.ResponseWriter, r *http.Request) error {
	var body secretBody
	if err := read(r, &body); err != nil {
		return err
	}
	if err := h.s.DeleteSecret(r.Context(), body.Origin, body.Name); err != nil {
		return err
	}
	return noContent(w)
}

func (h *handler) settings(w http.ResponseWriter, r *http.Request) error {
	s, err := h.s.Settings(r.Context())
	if err != nil {
		return err
	}
	return ok(w, s)
}

func (h *handler) putSettings(w http.ResponseWriter, r *http.Request) error {
	var body map[string]json.RawMessage
	if err := read(r, &body); err != nil {
		return err
	}
	if err := h.s.PutSettings(r.Context(), body); err != nil {
		return err
	}
	return noContent(w)
}

func (h *handler) settingsSchema(w http.ResponseWriter, r *http.Request) error {
	return ok(w, h.s.SettingsSchema())
}

// notFound は ErrNotFound に、何がないかの文を付ける。
func notFound(err error, format string, args ...any) error {
	if errors.Is(err, service.ErrNotFound) {
		return status(http.StatusNotFound, diag.List{{Message: fmt.Sprintf(format, args...)}})
	}
	return err
}

// Package api は、GUI と CLI が使う HTTP JSON API。すべて /api の下に置く。
//
// 手元からだけ使えるように、ホスト名が手元のもののときだけ答え、書き込みは JSON の要求だけを受ける
// (ほかのサイトのページからは、事前確認なしに送れない)。
// エラーはすべて {"errors": [{"path": JSON Pointer, "message": 文}]} で返す。
// path は、本文の検証の誤りなら送った本文の中、実行のエラーならシナリオの中を指す。
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/macrat/agentic-andy/internal/coordinator"
	"github.com/macrat/agentic-andy/internal/diag"
	"github.com/macrat/agentic-andy/internal/service"
)

// IsLocalHost は host(ポートを除く)が手元を指すか。
func IsLocalHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

const maxBody = 10 << 20

type handler struct {
	s   *service.Service
	log *slog.Logger
}

// New は API の http.Handler を返す。
func New(s *service.Service, c *coordinator.Coordinator, log *slog.Logger) http.Handler {
	h := &handler{s: s, log: log}
	mux := http.NewServeMux()
	route := func(pattern string, f func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := f(w, r); err != nil {
				h.error(w, r, err)
			}
		})
	}
	route("GET /api/schema", func(w http.ResponseWriter, r *http.Request) error { return ok(w, s.Schema(), nil) })
	route("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Tasks(r.Context())
		return ok(w, v, err)
	})
	route("GET /api/tasks/{name}", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Task(r.Context(), r.PathValue("name"))
		return ok(w, v, err)
	})
	route("DELETE /api/tasks/{name}", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.DeleteTask(r.Context(), r.PathValue("name")))
	})
	route("PUT /api/tasks/{name}/draft", func(w http.ResponseWriter, r *http.Request) error {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return status(http.StatusRequestEntityTooLarge, err)
		}
		v, err := s.PutDraft(r.Context(), r.PathValue("name"), raw)
		return ok(w, v, err)
	})
	route("DELETE /api/tasks/{name}/draft", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.DeleteDraft(r.Context(), r.PathValue("name")))
	})
	route("POST /api/tasks/{name}/approve", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Version string `json:"version"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		return noContent(w, s.Approve(r.Context(), r.PathValue("name"), body.Version))
	})
	route("PUT /api/tasks/{name}/enabled", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Enabled *bool `json:"enabled"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		if body.Enabled == nil {
			return diag.List{{Path: "/enabled", Message: "true か false"}}
		}
		return noContent(w, s.SetEnabled(r.Context(), r.PathValue("name"), *body.Enabled))
	})
	route("POST /api/tasks/{name}/runs", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Params map[string]any `json:"params"`
			// Trial なら試しに動かす(承認を待つ下書きがあればそれを動かし、作業フォルダの外に何かを残しうる操作(ほかで得たデータを送る操作や、保存・共有の値の書き換えなど)は動かさない)。
			Trial bool `json:"trial"`
		}
		if r.ContentLength != 0 {
			if err := read(r, &body); err != nil {
				return err
			}
		}
		start := s.Start
		if body.Trial {
			start = s.Trial
		}
		id, err := start(r.Context(), r.PathValue("name"), body.Params)
		return ok(w, map[string]string{"id": id}, err)
	})
	route("GET /api/scheduler", func(w http.ResponseWriter, r *http.Request) error {
		return ok(w, map[string]bool{"paused": s.SchedulerPaused()}, nil)
	})
	route("PUT /api/scheduler", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Paused *bool `json:"paused"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		if body.Paused == nil {
			return diag.List{{Path: "/paused", Message: "true か false"}}
		}
		return noContent(w, s.SetSchedulerPaused(r.Context(), *body.Paused))
	})
	route("GET /api/runs", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Runs(r.Context(), r.URL.Query().Get("task"))
		return ok(w, v, err)
	})
	route("GET /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Run(r.Context(), r.PathValue("id"))
		return ok(w, v, err)
	})
	route("GET /api/runs/{id}/events", h.runEvents)
	route("GET /api/events", h.allEvents)
	route("DELETE /api/runs/{id}", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.DeleteRun(r.Context(), r.PathValue("id")))
	})
	route("GET /api/artifacts", func(w http.ResponseWriter, r *http.Request) error {
		q := r.URL.Query()
		v, err := s.Artifacts(r.Context(), service.ArtifactFilter{Run: q.Get("run"), Task: q.Get("task")})
		return ok(w, v, err)
	})
	route("PUT /api/tasks/{name}/artifacts/{artifact}", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			// Content はファイルの中身の Base64。
			Content []byte `json:"content"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		v, err := s.PutArtifact(r.Context(), r.PathValue("name"), r.PathValue("artifact"), bytes.NewReader(body.Content))
		return ok(w, v, err)
	})
	route("GET /api/runs/{id}/artifacts/{name}", h.artifact)
	route("GET /api/kv", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Values(r.Context(), r.URL.Query().Get("store"))
		return ok(w, v, err)
	})
	route("PUT /api/kv/{store}/{key}", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Value any `json:"value"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		return noContent(w, s.SetValue(r.Context(), r.PathValue("store"), r.PathValue("key"), body.Value))
	})
	route("DELETE /api/kv/{store}/{key}", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.DeleteValue(r.Context(), r.PathValue("store"), r.PathValue("key")))
	})
	route("DELETE /api/runs/{id}/artifacts/{name}", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.DeleteArtifact(r.Context(), r.PathValue("id"), r.PathValue("name")))
	})
	route("GET /api/runs/{id}/investigation", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Investigation(r.Context(), r.PathValue("id"))
		return ok(w, v, err)
	})
	route("POST /api/runs/{id}/investigation", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.Reinvestigate(r.Context(), r.PathValue("id")))
	})
	route("POST /api/runs/{id}/investigation/fix", func(w http.ResponseWriter, r *http.Request) error {
		_, v, err := s.ApplyFix(r.Context(), r.PathValue("id"))
		return ok(w, v, err)
	})
	route("POST /api/runs/{id}/resume", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.Resume(r.Context(), r.PathValue("id")))
	})
	route("POST /api/runs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) error {
		return noContent(w, s.Cancel(r.Context(), r.PathValue("id")))
	})
	route("POST /api/runs/{id}/effects", func(w http.ResponseWriter, r *http.Request) error {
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
		return noContent(w, s.ResolveEffect(r.Context(), r.PathValue("id"), body.Key, *body.Done))
	})
	route("GET /api/secrets", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Secrets(r.Context())
		return ok(w, v, err)
	})
	route("PUT /api/secrets", func(w http.ResponseWriter, r *http.Request) error {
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
		return noContent(w, s.SetSecret(r.Context(), body.Origin, body.Name, body.Value))
	})
	route("DELETE /api/secrets", func(w http.ResponseWriter, r *http.Request) error {
		var body secretBody
		if err := read(r, &body); err != nil {
			return err
		}
		return noContent(w, s.DeleteSecret(r.Context(), body.Origin, body.Name))
	})
	route("GET /api/settings", func(w http.ResponseWriter, r *http.Request) error {
		v, err := s.Settings(r.Context())
		return ok(w, v, err)
	})
	route("PUT /api/settings", func(w http.ResponseWriter, r *http.Request) error {
		var body map[string]json.RawMessage
		if err := read(r, &body); err != nil {
			return err
		}
		return noContent(w, s.PutSettings(r.Context(), body))
	})
	route("GET /api/settings/schema", func(w http.ResponseWriter, r *http.Request) error {
		return ok(w, s.SettingsSchema(), nil)
	})
	route("GET /api/chat", func(w http.ResponseWriter, r *http.Request) error {
		v, err := c.Messages(r.Context())
		return ok(w, v, err)
	})
	route("POST /api/chat", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Text string            `json:"text"`
			Refs []coordinator.Ref `json:"refs"`
		}
		if err := read(r, &body); err != nil {
			return err
		}
		v, err := c.Send(r.Context(), body.Text, body.Refs)
		return ok(w, v, err)
	})
	route("/api/", func(w http.ResponseWriter, r *http.Request) error {
		return status(http.StatusNotFound, diag.List{{Message: "ない API です: " + r.Method + " " + r.URL.Path}})
	})
	return h.guard(mux)
}

// inline は、その場で開いてもスクリプトが動かない種類。ほかはダウンロードさせる。
// アーティファクトは外のサイトから来たものでありうるので、API と同じオリジンで HTML などを開かせない。
var inline = map[string]bool{
	"application/pdf": true, "application/json": true, "text/plain": true, "text/csv": true,
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
}

// artifact はアーティファクトの中身を返す。?download=1 か、その場で開くと危ない種類ならダウンロードさせる。
func (h *handler) artifact(w http.ResponseWriter, r *http.Request) error {
	f, a, err := h.s.OpenArtifact(r.Context(), r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		return err
	}
	defer f.Close()
	ctype := mime.TypeByExtension(filepath.Ext(a.Name))
	if ctype == "" {
		head := make([]byte, 512)
		n, _ := io.ReadFull(f, head)
		ctype = http.DetectContentType(head[:n])
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	}
	media, _, _ := mime.ParseMediaType(ctype)
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" || !inline[media] {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": a.Name}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, a.Name, a.Created, f)
	return nil
}

type secretBody struct {
	Origin string `json:"origin"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

func (h *handler) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hostname, _, err := net.SplitHostPort(host); err == nil {
			host = hostname
		}
		if !IsLocalHost(host) {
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
	switch {
	case errors.As(err, &se):
		code = se.code
	case errors.Is(err, service.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, service.ErrConflict):
		code = http.StatusConflict
	case diag.Is(err):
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

// ok は err がなければ v を返す。
func ok(w http.ResponseWriter, v any, err error) error {
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

// noContent は err がなければ本文なしで返す。
func noContent(w http.ResponseWriter, err error) error {
	if err != nil {
		return err
	}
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

// runEvents は実行の経過を Server-Sent Events で送る。始めにこれまでの経過を送り、そのあと新しい経過を送る。
// data は runner.Event の JSON で、id は通し番号。つなぎ直すときは Last-Event-ID から続ける。
func (h *handler) runEvents(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := h.s.RunExists(r.Context(), id); err != nil {
		return err
	}
	return h.stream(w, r, id, 0, func(e service.Event) []byte { return e.Body })
}

// allEvents はすべての実行の新しい経過を Server-Sent Events で送る。data は {seq, run, task, event}。
// 自動の起動の一時停止が切り替わったら、event: scheduler で {paused} を送る。
// つなぎ直すときは Last-Event-ID から続ける。
func (h *handler) allEvents(w http.ResponseWriter, r *http.Request) error {
	from, err := h.s.LastEventSeq(r.Context())
	if err != nil {
		return err
	}
	return h.stream(w, r, "", from, func(e service.Event) []byte {
		raw, _ := json.Marshal(e)
		return raw
	})
}

// stream は run の経過(空ならすべての実行)のうち、通し番号が Last-Event-ID か、それがなければ from より後のものを送り続ける。
func (h *handler) stream(w http.ResponseWriter, r *http.Request, run string, from int64, data func(service.Event) []byte) error {
	flusher, isFlusher := w.(http.Flusher)
	if !isFlusher {
		return fmt.Errorf("この接続では経過を送れません")
	}
	last := from
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil {
			return diag.List{{Message: "Last-Event-ID は通し番号: " + id}}
		}
		last = n
	}
	// 知らせを先に受け始め、読み出しとのあいだに足された経過を取りこぼさない
	notify, cancel := h.s.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	paused := h.s.SchedulerPaused()
	send := func() error {
		if now := h.s.SchedulerPaused(); run == "" && now != paused {
			paused = now
			fmt.Fprintf(w, "event: scheduler\ndata: {\"paused\":%t}\n\n", now)
		}
		events, err := h.s.Events(r.Context(), run, last)
		if err != nil {
			return err
		}
		for _, e := range events {
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, data(e))
			last = e.Seq
		}
		flusher.Flush()
		return nil
	}
	if err := send(); err != nil {
		h.log.Error("経過を読めません", "run", run, "error", err)
		return nil
	}
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-notify:
			if err := send(); err != nil {
				h.log.Error("経過を読めません", "run", run, "error", err)
				return nil
			}
		case <-heartbeat.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		}
	}
}

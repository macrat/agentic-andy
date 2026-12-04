package web_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/macrat/agentic-andy/internal/web"
)

func TestHandler(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "api "+r.Method+" "+r.URL.Path)
	})
	files := fstest.MapFS{
		"index.html":    {Data: []byte("<html>index</html>")},
		"assets/app.js": {Data: []byte("app()")},
	}
	h := web.Handler(api, files)

	for _, c := range []struct {
		method, path string
		code         int
		body         string
	}{
		{"GET", "/", 200, "<html>index</html>"},
		{"GET", "/index.html", 301, ""},
		{"GET", "/assets/app.js", 200, "app()"},
		{"GET", "/tasks/daily", 200, "<html>index</html>"},
		{"GET", "/assets/missing.js", 404, "404 page not found\n"},
		{"POST", "/tasks", 405, "画面のファイルは読むだけです\n"},
		{"GET", "/api/tasks", 200, "api GET /api/tasks"},
		{"PUT", "/api/tasks/a/draft", 200, "api PUT /api/tasks/a/draft"},
	} {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader("{}")))
			if rec.Code != c.code || (c.body != "" && rec.Body.String() != c.body) {
				t.Errorf("got %d %q, want %d %q", rec.Code, rec.Body.String(), c.code, c.body)
			}
		})
	}
}

func TestHandlerWithoutIndex(t *testing.T) {
	h := web.Handler(http.NotFoundHandler(), fstest.MapFS{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/tasks", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d, want 404", rec.Code)
	}
}

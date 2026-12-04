package main

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestStart(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := start("serve", []string{"-addr", "0.0.0.0:0"}, log); err == nil || !strings.Contains(err.Error(), "手元のアドレス") {
		t.Fatalf("手元以外のアドレスを受け付けた: %v", err)
	}

	s, err := start("serve", []string{"-addr", "127.0.0.1:0", "-data", t.TempDir()}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	for path, want := range map[string]string{
		"api/tasks": "[]",
		"":          "", // 画面(frontend/dist)
	} {
		res, err := http.Get(s.url + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || want != "" && strings.TrimSpace(string(body)) != want {
			t.Errorf("%s: got %d %q", path, res.StatusCode, body)
		}
	}
}

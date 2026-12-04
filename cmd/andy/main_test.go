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
	res, err := http.Get("http://" + s.addr + "/api/tasks")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if body, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
		t.Errorf("got %d %s", res.StatusCode, body)
	}
}

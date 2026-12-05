package main

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStart(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := start(config{addr: "0.0.0.0:0", dir: t.TempDir()}, log, nil); err == nil || !strings.Contains(err.Error(), "手元のアドレス") {
		t.Fatalf("手元以外のアドレスを受け付けた: %v", err)
	}

	s, err := start(config{addr: "127.0.0.1:0", dir: t.TempDir()}, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 画面が経過を流し続けてもらっている最中でも、すぐに止まる
	stream, err := http.Get(s.url + "api/events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer stream.Body.Close()
		begin := time.Now()
		if err := s.close(); err != nil {
			t.Error(err)
		}
		if d := time.Since(begin); d > time.Second {
			t.Errorf("止まるまで %v かかりました", d)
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

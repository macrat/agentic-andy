package secrets

import (
	"context"
	"errors"
	"testing"
)

func TestMemoryIsBoundToOrigin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var m Memory
	if err := m.Set(ctx, "https://example.com/login?x=1", "pw", "s3cret"); err != nil {
		t.Fatal(err)
	}
	if v, err := m.Get(ctx, "https://example.com", "pw"); err != nil || v != "s3cret" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	if _, err := m.Get(ctx, "https://evil.example.com", "pw"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other origin: %v", err)
	}
	if _, err := m.Get(ctx, "about:blank", "pw"); err == nil {
		t.Fatal("about:blank has no origin")
	}
}

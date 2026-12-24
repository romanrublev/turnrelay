package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDynamicStream(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d transitions", len(lines))
	}
	for i, phase := range []string{"initial allocation", "new account and relay", "backup after HTTP 429"} {
		if !strings.HasPrefix(lines[i], phase) {
			t.Fatalf("incorrect phase %d", i)
		}
	}
}

func TestCanceledHost(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

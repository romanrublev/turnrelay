package main

import (
	"bytes"
	"context"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
)

func TestPairedRestart(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), &out); err != nil {
		t.Fatalf("%s%v", out.String(), err)
	}
	t.Log(out.String())
	for _, want := range []string{
		"before restart: 2 allocations",
		"restarted TURN: 0 allocations",
		"after handover: 2 allocations, same sessions, both replies verified, recovery=",
		"Xray closed: 0 allocations, 0 active workers",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := turnrelay.Config{Server: netip.MustParseAddrPort("127.0.0.1:1234")}
	v, err := startXray(ctx, cfg, new([2]flow))
	if err == nil {
		v.Close()
		t.Fatal("started without TURN credentials")
	}
	if ctx.Err() != nil || !strings.Contains(err.Error(), "open flow 1") {
		t.Fatalf("expected immediate factory error, got %v", err)
	}
}

package mux

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestServerCloseDiscardsSessionsAndRejectsQueuedIO(t *testing.T) {
	s := NewServer(ServerOptions{Password: "pw"})
	pc := s.PacketConn()
	addr := SessionAddr{1}
	sess := s.join(addr, 1, nil)
	s.leave(sess) // still addressable during the handover grace period
	s.up <- serverPacket{b: []byte("up"), addr: addr}
	if _, err := pc.WriteTo([]byte("down"), addr); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if s.lookup(addr) != nil {
		t.Error("closed server retained a session")
	}
	for range 100 {
		if n, from, err := pc.ReadFrom(make([]byte, 8)); n != 0 || from != nil || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read after close returned %d bytes from %v, err %v", n, from, err)
		}
		if n, err := pc.WriteTo([]byte("more"), addr); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("write after close returned %d bytes, err %v", n, err)
		}
	}
	if len(sess.down) != 1 {
		t.Fatal("write reached a retired queue")
	}
}

func TestPoolRejectsQueuedIOAfterCancellationOrClose(t *testing.T) {
	p := New(Options{Workers: 1})
	defer p.Close()
	p.down <- []byte("queued")
	check := func(ctx context.Context, want error) {
		t.Helper()
		for range 100 {
			if b, err := p.Read(ctx); b != nil || !errors.Is(err, want) {
				t.Fatalf("read returned %q, err %v, want %v", b, err, want)
			}
			if err := p.Write(ctx, []byte("more")); !errors.Is(err, want) {
				t.Fatalf("write returned %v, want %v", err, want)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, context.Canceled)
	p.Close()
	check(t.Context(), net.ErrClosed)
}

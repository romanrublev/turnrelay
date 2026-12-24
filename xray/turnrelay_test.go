package xray_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
)

func pairedRelay(t *testing.T) (*turntest.Server, *obfstest.Server, turnrelay.Config) {
	t.Helper()
	relay := turntest.Start(t)
	peer := obfstest.ListenSRTP(t)
	return relay, peer, turnrelay.Config{
		TURNServer: relay.Addr(), TURNUsername: relay.Username, TURNPassword: relay.Password,
		Server: peer.Addr().AddrPort(), Password: "local-test", Connections: 1,
	}
}

func sendToPeer(t *testing.T, c net.Conn, pipe net.PacketConn, msg string) net.Addr {
	t.Helper()
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
	var b [128]byte
	n, from, err := pipe.ReadFrom(b[:])
	if err != nil || string(b[:n]) != msg {
		t.Fatalf("paired node received %q, %v, want %q", b[:n], err, msg)
	}
	return from
}

func TestTurnRelay(t *testing.T) {
	for _, mode := range []string{"static", "host"} {
		t.Run(mode, func(t *testing.T) { checkTurnRelay(t, mode) })
	}
}

func checkTurnRelay(t *testing.T, mode string) {
	relay, peer, cfg := pairedRelay(t)
	if mode == "host" {
		cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword = "", "", ""
		cfg.Sources = []string{"paired"}
		cfg.Fetcher = func(ctx context.Context, id string) (provider.Credential, error) {
			if id != "paired" {
				return provider.Credential{}, errors.New("unexpected source")
			}
			return provider.Credential{Username: relay.Username, Password: relay.Password, Relays: []string{relay.Addr()}}, nil
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	server := mux.NewServer(mux.ServerOptions{Password: cfg.Password})
	defer server.Close()
	go func() {
		conn, err := peer.Accept(ctx)
		if err == nil {
			_ = server.Handle(ctx, conn)
		}
	}()

	v := start(t, peer.Addr(), func(ctx context.Context) (net.PacketConn, error) {
		return turnrelay.OpenPacket(ctx, cfg)
	})
	c := dial(t, ctx, v, xnet.DestinationFromAddr(peer.Addr()))
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"through TURN", "second packet"} {
		from := sendToPeer(t, c, pipe, msg)
		if _, err := pipe.WriteTo([]byte(msg), from); err != nil {
			t.Fatal(err)
		}
		read(t, c, msg)
	}
	if relay.Allocations() != 1 {
		t.Fatalf("expected one live TURN allocation, got %d", relay.Allocations())
	}
}

func TestTurnRelayRestart(t *testing.T) {
	relay, peer, cfg := pairedRelay(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	server := mux.NewServer(mux.ServerOptions{
		Password: cfg.Password, AllocationIdleTimeout: 2 * time.Second,
	})
	defer server.Close()
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var handlers sync.WaitGroup
	acceptPair := func() {
		t.Helper()
		for range 2 {
			conn, err := peer.Accept(ctx)
			if err != nil {
				t.Fatal(err)
			}
			handlers.Go(func() { _ = server.Handle(ctx, conn) })
		}
	}

	// Retain the host's per-flow dialers for explicit path-change signals.
	// Each handler context owns the lifetime of its worker.
	opened := make(chan *turnrelay.Dialer, 2)
	v := start(t, peer.Addr(), func(flow context.Context) (net.PacketConn, error) {
		d, err := turnrelay.New(cfg)
		if err != nil {
			return nil, err
		}
		if err := d.Start(flow); err != nil {
			return nil, err
		}
		pc, err := d.ListenPacket(flow, cfg.Server)
		if err != nil {
			_ = d.Close()
			return nil, err
		}
		opened <- d
		return pc, nil
	})
	dest := xnet.DestinationFromAddr(peer.Addr())
	first, second := dial(t, ctx, v, dest), dial(t, ctx, v, dest)
	acceptPair()

	exchange := func(phase string) (net.Addr, net.Addr) {
		t.Helper()
		a := sendToPeer(t, first, pipe, "one "+phase)
		b := sendToPeer(t, second, pipe, "two "+phase)
		if a == b {
			t.Fatal("flows share a mux session")
		}
		// Queue both replies in reverse order before reading either flow.
		if _, err := pipe.WriteTo([]byte("reply two "+phase), b); err != nil {
			t.Fatal(err)
		}
		if _, err := pipe.WriteTo([]byte("reply one "+phase), a); err != nil {
			t.Fatal(err)
		}
		read(t, first, "reply one "+phase)
		read(t, second, "reply two "+phase)
		return a, b
	}
	a, b := exchange("before")
	if n := relay.Allocations(); n != 2 {
		t.Fatalf("got %d TURN allocations before restart, want 2", n)
	}
	if n := len(opened); n != 2 {
		t.Fatalf("expected two dialers, got %d", n)
	}
	d1, d2 := <-opened, <-opened
	r1, r2 := d1.Stats().Restarts, d2.Stats().Restarts
	relay.Restart(t)
	if n := relay.Allocations(); n != 0 {
		t.Fatalf("got %d TURN allocations immediately after restart, want 0", n)
	}
	// Lost SRTP allocations can consume replies until their idle timers fire.
	handlers.Wait()
	d1.Handover("local TURN restart")
	d2.Handover("local TURN restart")
	acceptPair()
	if x, y := exchange("after"); x != a || y != b {
		t.Fatalf("mux sessions changed from %v, %v to %v, %v", a, b, x, y)
	}
	if n := relay.Allocations(); n != 2 || d1.Stats().Restarts <= r1 || d2.Stats().Restarts <= r2 {
		t.Fatalf("expected two new allocations, got %d, workers %+v and %+v", n, d1.Stats(), d2.Stats())
	}

	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	timeout := time.After(3 * time.Second)
	for relay.Allocations() != 0 || d1.Stats().Active != 0 || d2.Stats().Active != 0 {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-timeout:
			t.Fatalf("after shutdown: %d allocations, workers %+v and %+v", relay.Allocations(), d1.Stats(), d2.Stats())
		}
	}
	for _, d := range []*turnrelay.Dialer{d1, d2} {
		if err := d.WaitReady(ctx, 1); err != net.ErrClosed {
			t.Fatalf("expected closed worker pool, got %v", err)
		}
	}
	for _, c := range []net.Conn{first, second} {
		// Xray's connection does not enforce SetReadDeadline. Bound the
		// assertion independently so a broken close cannot stall the suite.
		result := make(chan error, 1)
		go func() {
			_, err := c.Read(make([]byte, 1))
			result <- err
		}()
		select {
		case <-ctx.Done():
			t.Fatalf("flow did not close before deadline: %v", ctx.Err())
		case err := <-result:
			if err == nil || ctx.Err() != nil {
				t.Fatalf("expected closed flow before deadline, read=%v context=%v", err, ctx.Err())
			}
		}
	}
}

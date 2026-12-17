// Run from a temporary module with test/compat/host.sh.
package host_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func TestHostRenewal(t *testing.T) {
	cert, err := obfs.GenerateServerCert()
	if err != nil {
		t.Fatal(err)
	}
	listener := obfstest.ListenSRTPCert(t, &cert)
	cfg := turnrelay.Config{
		Server: listener.Addr().AddrPort(), Password: "loopback",
		ServerFingerprint: obfs.CertFingerprint(cert),
		Sources:           []string{"fixture"},
	}
	peer := mux.NewServer(mux.ServerOptions{Password: cfg.Password})
	defer peer.Close()
	ctx := t.Context()
	go func() {
		for {
			c, err := listener.Accept(ctx)
			if err != nil {
				return
			}
			go func() { _ = peer.Handle(ctx, c) }()
		}
	}()

	// Separate live endpoints make reuse of the old relay observable.
	first, next := turntest.Start(t), turntest.Start(t)
	runSession(t, cfg, peer.PacketConn(), first, true)
	runSession(t, cfg, peer.PacketConn(), next, false)
}

func runSession(t *testing.T, cfg turnrelay.Config, peer net.PacketConn, relay *turntest.Server, cancelFirst bool) {
	t.Helper()
	cfg.Fetcher = func(ctx context.Context, id string) (provider.Credential, error) {
		if err := ctx.Err(); err != nil {
			return provider.Credential{}, err
		}
		addr, err := netip.ParseAddrPort(relay.Addr())
		if id != "fixture" || err != nil || !addr.Addr().IsLoopback() || addr.Port() == 0 ||
			relay.Username == "" || relay.Password == "" {
			return provider.Credential{}, errors.New("invalid fixture credential")
		}
		return provider.Credential{
			Link: id, Username: relay.Username, Password: relay.Password,
			Relays: []string{addr.String()}, FetchedAt: time.Now(),
		}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pc, err := turnrelay.OpenPacket(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if n := relay.Allocations(); n != 1 {
		t.Fatalf("got %d allocations on selected relay, want 1", n)
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, conn := range []net.PacketConn{peer, pc} {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	dst := net.UDPAddrFromAddrPort(cfg.Server)
	if _, err := pc.WriteTo(make([]byte, turnrelay.MaxPayload+1), dst); !errors.Is(err, mux.ErrDatagramSize) {
		t.Fatalf("oversized write: %v", err)
	}
	if _, err := pc.WriteTo([]byte("wrong peer"), &net.UDPAddr{}); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("wrong destination: %v", err)
	}
	payload := bytes.Repeat([]byte{42}, turnrelay.MaxPayload)
	if n, err := pc.WriteTo(payload, dst); err != nil || n != len(payload) {
		t.Fatalf("send %d bytes: %v", n, err)
	}
	var buf [turnrelay.MaxPayload + 1]byte
	n, session, err := peer.ReadFrom(buf[:])
	if err != nil || !bytes.Equal(buf[:n], payload) {
		t.Fatalf("peer received %d bytes: %v", n, err)
	}
	if _, err := peer.WriteTo([]byte("ack"), session); err != nil {
		t.Fatal(err)
	}
	if n, from, err := pc.ReadFrom(buf[:]); err != nil || string(buf[:n]) != "ack" || from == nil || from.String() != dst.String() {
		t.Fatalf("reply from %v, %d bytes: %v", from, n, err)
	}
	if cancelFirst {
		cancel()
	} else if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pc.ReadFrom(buf[:]); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read after shutdown: %v", err)
	}
	// TURN processes deletion asynchronously. Check it before deferred cleanup.
	until := time.Now().Add(3 * time.Second)
	for relay.Allocations() != 0 {
		if time.Now().After(until) {
			t.Fatal("allocation still active after shutdown")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cancelFirst && ctx.Err() != nil {
		t.Fatal("session expired before explicit close could be verified")
	}
}

func TestHostBackpressure(t *testing.T) {
	// Hold the worker in Fetcher so no datagram can drain from the queue.
	cfg := turnrelay.Config{
		Server: netip.MustParseAddrPort("127.0.0.1:12345"),
		Fetcher: func(ctx context.Context, _ string) (provider.Credential, error) {
			<-ctx.Done()
			return provider.Credential{}, ctx.Err()
		},
		Connections: turnrelay.MaxConnections + 1,
	}
	if _, err := turnrelay.New(cfg); err == nil {
		t.Fatal("accepted too many workers")
	}
	cfg.Connections = 1
	d, err := turnrelay.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := d.DialContext(ctx, "udp", cfg.Server)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := d.ListenPacket(ctx, cfg.Server); !errors.Is(err, turnrelay.ErrInUse) {
		t.Fatalf("second view: %v", err)
	}
	payload := make([]byte, turnrelay.MaxPayload)
	for i := range mux.DefaultUplinkQueue {
		if _, err := c.Write(payload); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	if err := c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(payload); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("write to full queue: %v", err)
	}
}

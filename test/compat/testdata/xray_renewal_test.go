// Copied into the Xray adapter tests when using the local core.
// The released core does not yet expose the provider manager.
package xray_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/static"
	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
)

func TestEmbeddedProviderRenewal(t *testing.T) {
	first, peer, cfg := pairedRelay(t)
	next := turntest.Start(t)
	var calls atomic.Int32
	manager, err := provider.NewManager(map[string]provider.Fetcher{
		"paired": func(ctx context.Context, id string) (provider.Credential, error) {
			if calls.Add(1) == 1 {
				c, err := static.New(first.Addr(), first.Username, first.Password)(ctx, id)
				c.ExpiresAt = c.FetchedAt.Add(8 * time.Second)
				return c, err
			}
			return static.New(next.Addr(), next.Username, next.Password)(ctx, id)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword = "", "", ""
	cfg.Fetcher = manager.Fetch
	cfg.Sources = []string{"paired"}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	server := mux.NewServer(mux.ServerOptions{Password: cfg.Password, AllocationIdleTimeout: 2 * time.Second})
	defer server.Close()
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	v := start(t, peer.Addr(), func(flow context.Context) (net.PacketConn, error) {
		return turnrelay.OpenPacket(flow, cfg)
	})
	c := dial(t, ctx, v, xnet.DestinationFromAddr(peer.Addr()))
	var session net.Addr
	var retired chan struct{}
	for i, relay := range []*turntest.Server{first, next} {
		conn, err := peer.Accept(ctx)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); _ = server.Handle(ctx, conn) }()
		// The retired peer handler can consume replies until its idle timer fires.
		if retired != nil {
			select {
			case <-retired:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		retired = done
		if relay.Allocations() != 1 {
			t.Fatalf("expected one allocation on relay %d", i)
		}
		msg := []string{"before renewal", "after renewal"}[i]
		addr := sendToPeer(t, c, pipe, msg)
		if session != nil && addr != session {
			t.Fatal("renewal changed the mux session")
		}
		session = addr
		if _, err := pipe.WriteTo([]byte(msg), addr); err != nil {
			t.Fatal(err)
		}
		read(t, c, msg)
	}
	if calls.Load() != 2 || first.Allocations() != 0 {
		t.Fatalf("calls=%d old allocations=%d", calls.Load(), first.Allocations())
	}
}

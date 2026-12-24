package finalmask

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
	"github.com/romanrublev/turnrelay/relay/turntest"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
)

// Two independent pools share a manager. The first 429 must suppress the
// other pool's renewal request without blocking either fallback allocation.
func TestMKCPSharedIssuer(t *testing.T) {
	first, spare := turntest.Start(t), turntest.Start(t)
	var primaryCalls, spareCalls atomic.Int32
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		relay, ttl := first, 4
		switch r.URL.Path {
		case "/primary":
			if primaryCalls.Add(1) > 2 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
		case "/spare":
			spareCalls.Add(1)
			relay, ttl = spare, 60
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"username":%q,"password":%q,"relays":[%q],"ttl":%d}`, relay.Username, relay.Password, relay.Addr(), ttl)
	}))
	t.Cleanup(issuer.Close)
	source := func(path string, relay *turntest.Server) provider.Fetcher {
		fetch, err := httpturn.New(httpturn.Options{
			Endpoint: issuer.URL + path, Client: issuer.Client(), AllowedRelays: []string{relay.Addr()},
		})
		if err != nil {
			t.Fatal(err)
		}
		return fetch
	}
	manager, err := provider.NewManager(map[string]provider.Fetcher{
		"primary": source("/primary", first), "spare": source("/spare", spare),
	})
	if err != nil {
		t.Fatal(err)
	}
	f := loopbackWithTURN(t, first, turnrelay.Config{
		Sources: []string{"primary"}, Fetcher: manager.Fetch,
		TURNFallbacks: []turnrelay.TURNEndpoint{{Source: "spare", Transport: turnrelay.TransportUDP}},
	}, 20*time.Second)
	watched := observedMask{serverMask{f.server, f.config.Server}, make(chan struct{})}
	f.serverMask = internet.NewFinalMask(nil, []internet.UDPMask{watched}, nil)
	var listener *kcp.Listener
	var other *fixture
	withMKCP(t, f, func(p mkcpPair) {
		listener = p.listener
		other = f.addClient(t)
		cfg := &internet.MemoryStreamConfig{ProtocolSettings: kcp.NewConfig(), FinalMask: other.clientMask}
		c, err := kcp.DialKCP(f.ctx, f.dest, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer c.(*kcp.Connection).SetState(kcp.StateTerminated)
		deadline, _ := f.ctx.Deadline()
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		tag := []byte("second")
		if _, err := c.Write(tag); err != nil {
			t.Fatal(err)
		}
		var s net.Conn
		select {
		case s = <-p.accepted:
		case <-f.ctx.Done():
			t.Fatal(f.ctx.Err())
		}
		defer s.(*kcp.Connection).SetState(kcp.StateTerminated)
		defer func() {
			// Quiesce the listener before terminating either conversation.
			f.server.Close()
			select {
			case <-watched.stopped:
			case <-f.ctx.Done():
				t.Error("listener did not stop")
			}
		}()
		if err := s.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		checkBytes(t, s, tag)
		if logicalPeer(t, s.RemoteAddr()).String() == logicalPeer(t, p.server.RemoteAddr()).String() {
			t.Fatal("two sessions share one mKCP peer")
		}
		pairs := []streamPair{{f: f, client: p.client, server: p.server}, {f: other, client: c, server: s}}
		if first.Allocations() != 2 || spare.Allocations() != 0 || p.listener.ActiveConnections() != 2 {
			t.Fatal("expected two initial mKCP sessions on the primary")
		}
		// Keep writing tagged data in both directions through the transition.
		// transferAll uses the original endpoints and verifies every byte.
		transferAll(t, pairs, 0)
		rounds := 1
		for first.Allocations() != 0 || spare.Allocations() != 2 || f.client.Stats().Active != 1 || other.client.Stats().Active != 1 {
			select {
			case <-f.ctx.Done():
				t.Fatal("shared issuer failover timed out")
			case <-time.After(100 * time.Millisecond):
			}
			transferAll(t, pairs, byte(rounds))
			rounds++
		}
		transferAll(t, pairs, byte(rounds))
		if primaryCalls.Load() != 3 || spareCalls.Load() != 2 {
			t.Fatalf("expected one shared 429, primary requests=%d backup requests=%d", primaryCalls.Load(), spareCalls.Load())
		}
		for i, pair := range pairs {
			st := pair.f.client.Stats()
			if st.Restarts != 1 || st.RefreshPausedUntil.IsZero() || st.Active != 1 {
				t.Fatalf("client %d unexpected failover: %+v", i, st)
			}
		}
		if p.listener.ActiveConnections() != 2 || len(p.accepted) != 0 {
			t.Fatal("mKCP streams replaced during failover")
		}
		t.Logf("shared 429, 2 original mKCP streams, 2 backup allocations, %d verified bidirectional rounds", rounds+1)
	})

	for _, client := range []*fixture{f, other} {
		if err := client.client.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for listener.ActiveConnections() != 0 || first.Allocations() != 0 || spare.Allocations() != 0 {
		select {
		case <-f.ctx.Done():
			t.Fatal("mKCP or TURN still active after shutdown")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

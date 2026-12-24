package finalmask

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
	"github.com/romanrublev/turnrelay/relay/turntest"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
)

// Exercise an ordinary renewal followed by an issuer rate limit. Transfer
// data throughout both transitions, without Handover or a second DialKCP.
func TestMKCPDynamicProviders(t *testing.T) {
	for _, kind := range []tr.TURNTransport{tr.TransportUDP, tr.TransportTCP, tr.TransportTLS} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			cfg := tr.Config{TURNTransport: kind}
			spare := tr.TURNEndpoint{Source: "backup", Transport: kind}
			var first, renewed, backup *turntest.Server
			switch kind {
			case tr.TransportUDP:
				first, renewed, backup = turntest.Start(t), turntest.Start(t), turntest.Start(t)
			case tr.TransportTCP:
				first, renewed, backup = turntest.StartTCP(t), turntest.StartTCP(t), turntest.StartTCP(t)
			case tr.TransportTLS:
				// Each listener has a unique test CA. Renew on the original
				// address before switching to the backup and its own CA.
				cfg.TURNTLS, spare.TLS = &tr.TLSOptions{}, &tr.TLSOptions{}
				first, cfg.TURNTLS.RootCAs = turntest.StartTLS(t)
				renewed = first
				backup, spare.TLS.RootCAs = turntest.StartTLS(t)
			}
			var calls, failovers atomic.Int32
			issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var target *turntest.Server
				ttl := 4
				switch r.URL.Path {
				case "/primary":
					switch calls.Add(1) {
					case 1:
						target = first
					case 2:
						target = renewed
					default:
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
				case "/backup":
					failovers.Add(1)
					target, ttl = backup, 60
				default:
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"username":%q,"password":%q,"relays":[%q],"ttl":%d}`, target.Username, target.Password, target.Addr(), ttl)
			}))
			t.Cleanup(issuer.Close)
			source := func(path string, relays ...string) provider.Fetcher {
				fetch, err := httpturn.New(httpturn.Options{Endpoint: issuer.URL + path, Client: issuer.Client(), AllowedRelays: relays})
				if err != nil {
					t.Fatal(err)
				}
				return fetch
			}
			manager, err := provider.NewManager(map[string]provider.Fetcher{
				"primary": source("/primary", first.Addr(), renewed.Addr()),
				"backup":  source("/backup", backup.Addr()),
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg.Fetcher, cfg.Sources, cfg.TURNFallbacks = manager.Fetch, []string{"primary"}, []tr.TURNEndpoint{spare}
			f := loopbackWithTURN(t, first, cfg, 25*time.Second)
			watched := observedMask{serverMask{f.server, f.config.Server}, make(chan struct{})}
			f.serverMask = internet.NewFinalMask(nil, []internet.UDPMask{watched}, nil)
			var listener *kcp.Listener
			withMKCP(t, f, func(p mkcpPair) {
				listener = p.listener
				defer func() {
					f.server.Close()
					select {
					case <-watched.stopped:
					case <-f.ctx.Done():
						t.Error("listener still reading during shutdown")
					}
				}()
				peer := p.server.RemoteAddr().String()
				started := time.Now()
				var slowest time.Duration
				rounds := 0
				exchange := func() {
					t.Helper()
					slowest = max(slowest, p.exchange(t, 4096))
					rounds++
					if p.listener.ActiveConnections() != 1 || len(p.accepted) != 0 || p.server.RemoteAddr().String() != peer {
						t.Fatal("mKCP opened a second connection or changed peer")
					}
				}
				exchange()
				for step, target := range []*turntest.Server{renewed, backup} {
					for {
						st := f.client.Stats()
						if st.Restarts > step+1 || f.ctx.Err() != nil {
							t.Fatalf("transition %d: %+v", step+1, st)
						}
						if st.Restarts == step+1 && st.Active == 1 && target.Allocations() == 1 {
							// A complete exchange started after activation rules
							// out counting bytes queued by the previous route.
							exchange()
							break
						}
						time.Sleep(40 * time.Millisecond)
						exchange()
					}
					t.Logf("step=%d elapsed=%v rounds=%d max_exchange=%v", step+1, time.Since(started).Round(time.Millisecond), rounds, slowest.Round(time.Millisecond))
				}
				st := f.client.Stats()
				if calls.Load() != 3 || failovers.Load() != 1 || st.Restarts != 2 || st.RefreshPausedUntil.IsZero() {
					t.Fatalf("requests=%d backup=%d stats=%+v", calls.Load(), failovers.Load(), st)
				}
				p.exchange(t, 32<<10)
				if len(p.accepted) > 0 || p.listener.ActiveConnections() != 1 {
					t.Fatal("unexpected extra mKCP stream")
				}
			})
			if err := f.client.Close(); err != nil {
				t.Fatal(err)
			}
			for listener.ActiveConnections() != 0 || first.Allocations() != 0 || renewed.Allocations() != 0 || backup.Allocations() != 0 {
				select {
				case <-f.ctx.Done():
					t.Fatal("mKCP or TURN still active after shutdown")
				case <-time.After(10 * time.Millisecond):
				}
			}
		})
	}
}

package turnrelay_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

// Exercise the actual HTTPS client, pool and TURN allocations, including
// a rate limit on renewal. Keep the application connection throughout.
func TestDynamicIssuer(t *testing.T) {
	for _, limited := range []bool{false, true} {
		t.Run(fmt.Sprintf("limited=%t", limited), func(t *testing.T) {
			t.Parallel()
			peer := echoVPS(t)
			first, next, spare := turntest.Start(t), turntest.Start(t), turntest.Start(t)
			var requests, fallback atomic.Int32
			issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				relay, ttl := first, 3
				switch r.URL.Path {
				case "/primary":
					if requests.Add(1) > 1 {
						if limited {
							w.WriteHeader(http.StatusTooManyRequests)
							return
						}
						relay, ttl = next, 60
					}
				case "/spare":
					fallback.Add(1)
					relay, ttl = spare, 60
				default:
					http.NotFound(w, r)
					return
				}
				fmt.Fprintf(w, `{"username":%q,"password":%q,"relays":[%q],"ttl":%d}`, relay.Username, relay.Password, relay.Addr(), ttl)
			}))
			t.Cleanup(issuer.Close)
			source := func(path string, allowed ...string) provider.Fetcher {
				f, err := httpturn.New(httpturn.Options{Endpoint: issuer.URL + path, Client: issuer.Client(), AllowedRelays: allowed})
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
			m, err := provider.NewManager(map[string]provider.Fetcher{
				"primary": source("/primary", first.Addr(), next.Addr()),
				"spare":   source("/spare", spare.Addr()),
			})
			if err != nil {
				t.Fatal(err)
			}
			d, c := startTransport(t, tr.Config{
				Server: peer.Addr().AddrPort(), Sources: []string{"primary"}, Fetcher: m.Fetch,
				TURNFallbacks: []tr.TURNEndpoint{{Source: "spare", Transport: tr.TransportUDP}},
			})
			checkEcho(t, d, c, 0)
			if first.Allocations() != 1 {
				t.Fatal("missing initial allocation")
			}
			checkEcho(t, d, c, 1)
			if requests.Load() != 2 || d.Stats().RefreshPausedUntil.IsZero() == limited {
				t.Fatal("unexpected refresh or rate limit")
			}
			if limited {
				if fallback.Load() != 1 || spare.Allocations() != 1 {
					t.Fatal("backup did not take over")
				}
			} else if fallback.Load() != 0 || next.Allocations() != 1 {
				t.Fatal("renewal changed source")
			}
		})
	}
}

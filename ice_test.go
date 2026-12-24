package turnrelay_test

import (
	"context"
	"net"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/ice"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func TestICETransportBinding(t *testing.T) {
	for _, kind := range []tr.TURNTransport{tr.TransportUDP, tr.TransportTCP, tr.TransportTLS} {
		t.Run(string(kind), func(t *testing.T) {
			peer := echoVPS(t)
			secure, roots := turntest.StartTLS(t)
			backup := turntest.Start(t)
			server := ice.Server{Username: secure.Username, Credential: secure.Password, URLs: []string{"turns:" + secure.Addr()}}
			cfg := tr.Config{
				Server:        peer.Addr().AddrPort(),
				TURNTransport: kind,
				Fetcher: func(context.Context, string) (provider.Credential, error) {
					return server.ForTransport(tr.TransportTLS, time.Now().Add(time.Minute))
				},
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					if kind != tr.TransportTLS && addr != backup.Addr() {
						t.Error("dialed the TLS-only relay on a plaintext route")
					}
					return new(net.Dialer).DialContext(ctx, network, addr)
				},
			}
			restarts := 1
			if kind == tr.TransportTLS {
				cfg.TURNTLS = &tr.TLSOptions{RootCAs: roots}
				restarts = 0
			} else {
				cfg.TURNFallbacks = []tr.TURNEndpoint{{Transport: tr.TransportUDP, Server: backup.Addr(), Username: backup.Username, Password: backup.Password}}
			}
			d, c := startTransport(t, cfg)
			checkEcho(t, d, c, restarts)
			if secure.Allocations() != 1-restarts || backup.Allocations() != restarts {
				t.Fatal("unexpected route")
			}
		})
	}
}

package turnrelay_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/static"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func TestLiveCredentialRenewal(t *testing.T) {
	for _, mode := range []string{"success", "rate-limit", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			checkRenewal(t, mode)
		})
	}
}

func checkRenewal(t *testing.T, mode string) {
	first, next, backup := turntest.Start(t), turntest.Start(t), turntest.Start(t)
	hellos := make(chan [16]byte, 4)
	peer := echoVPSWithHello(t, func(id [16]byte) {
		select {
		case hellos <- id:
		case <-t.Context().Done():
		}
	})
	var calls atomic.Int32
	refresh := make(chan struct{}, 1)
	stopped := make(chan struct{}, 1)
	m, err := provider.NewManager(map[string]provider.Fetcher{
		"primary": func(ctx context.Context, id string) (provider.Credential, error) {
			if calls.Add(1) == 1 {
				c, err := static.New(first.Addr(), first.Username, first.Password)(ctx, id)
				c.ExpiresAt = c.FetchedAt.Add(7 * time.Second)
				return c, err
			}
			if first.Allocations() != 1 {
				t.Error("old allocation closed before refresh")
			}
			refresh <- struct{}{}
			switch mode {
			case "rate-limit":
				return provider.Credential{}, provider.ErrRateLimited
			case "cancel":
				<-ctx.Done()
				stopped <- struct{}{}
				return provider.Credential{}, ctx.Err()
			}
			return static.New(next.Addr(), next.Username, next.Password)(ctx, id)
		},
		"backup": static.New(backup.Addr(), backup.Username, backup.Password),
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := tr.Config{Server: peer.Addr().AddrPort(), Sources: []string{"primary"}, Fetcher: m.Fetch,
		TURNFallbacks: []tr.TURNEndpoint{{Source: "backup", Transport: tr.TransportUDP}}}
	d, c := startTransport(t, cfg)
	var session [16]byte
	want := []*turntest.Server{first, next, backup}
	if mode != "success" {
		want = []*turntest.Server{first, backup}
	}
	for i, relay := range want {
		if i == 1 {
			select {
			case <-refresh:
			case <-time.After(10 * time.Second):
				t.Fatal("no automatic refresh")
			}
			if mode == "cancel" {
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-stopped:
				default:
					t.Fatal("Close returned before the refresh stopped")
				}
				return
			}
		}
		if i == 2 {
			d.Handover("test fallback")
		}
		checkEcho(t, d, c, i)
		if relay.Allocations() != 1 {
			t.Fatalf("missing allocation on relay %d", i)
		}
		select {
		case id := <-hellos:
			if i == 0 {
				session = id
			} else if id != session {
				t.Fatal("session changed during renewal")
			}
		case <-time.After(time.Second):
			t.Fatal("missing hello")
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("unexpected fetch count %d", calls.Load())
	}
}

func TestNamedFallback(t *testing.T) {
	for _, mode := range []string{"rate-limit", "invalid", "error", "expired"} {
		t.Run(mode, func(t *testing.T) {
			peer := echoVPS(t)
			backup, roots := turntest.StartTLS(t)
			const secret = "private-test-token"
			m, err := provider.NewManager(map[string]provider.Fetcher{
				"default": func(context.Context, string) (provider.Credential, error) {
					switch mode {
					case "rate-limit":
						return provider.Credential{}, provider.ErrRateLimited
					case "expired":
						return provider.Credential{Username: "u", Password: "p", Relays: []string{"127.0.0.1:3478"}, ExpiresAt: time.Now().Add(-1 * time.Second)}, nil
					case "error":
						return provider.Credential{}, errors.New(secret)
					default:
						return provider.Credential{}, nil
					}
				},
				secret: static.New(backup.Addr(), backup.Username, backup.Password),
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg := tr.Config{Server: peer.Addr().AddrPort(), Fetcher: m.Fetch, TURNTransport: tr.TransportTLS,
				TURNFallbacks: []tr.TURNEndpoint{{Source: secret, Transport: tr.TransportTLS, TLS: &tr.TLSOptions{RootCAs: roots}}}}
			d, c := startTransport(t, cfg)
			checkEcho(t, d, c, 1)
			st := d.Stats()
			if strings.Contains(st.LastError, secret) || st.Restarts != 1 || backup.Allocations() != 1 || st.RefreshPausedUntil.IsZero() != (mode != "rate-limit") {
				t.Fatalf("unexpected status %+v", st)
			}
		})
	}
}

func TestFallbackSourceValidation(t *testing.T) {
	cfg := tr.Config{Server: netip.MustParseAddrPort("192.0.2.1:2000"), TURNServer: "relay:3478", TURNUsername: "a", TURNPassword: "b",
		TURNFallbacks: []tr.TURNEndpoint{{Source: "backup", Transport: tr.TransportUDP}}}
	if _, err := tr.New(cfg); err == nil {
		t.Fatal("source without fetcher")
	}
	cfg.Fetcher = static.New(cfg.TURNServer, "a", "b")
	cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword = "", "", ""
	cfg.TURNFallbacks[0].Username = "a"
	if _, err := tr.New(cfg); err == nil {
		t.Fatal("accepted ambiguous fallback")
	}
	cfg.TURNFallbacks[0].Username = ""
	cfg.TURNTransport = tr.TransportTLS
	if _, err := tr.New(cfg); err == nil {
		t.Fatal("accepted TLS downgrade")
	}
}

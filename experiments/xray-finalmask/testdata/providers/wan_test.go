package finalmask

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/httpturn"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
)

// Only the staged build has the local Core's SinglePath option. The ordinary
// v1.1 fixture rejects dynamic requests instead of silently running another mode.
func init() {
	wanDynamicExit = func(l *nodeLab, t *testing.T, password string) {
		l.startExitWithOptions(t, 1, mux.ServerOptions{
			Password: password, AllocationIdleTimeout: 5 * time.Second, SinglePath: true,
		})
	}
}

func TestWANDynamicLoopback(t *testing.T) {
	runWAN(t, netip.MustParseAddrPort("127.0.0.1:0"), dynamicExchange)
}

func TestWANDynamic(t *testing.T) {
	runWAN(t, wanTarget(t), dynamicExchange)
}

// Exercise a change of TURN account on one fixed, authenticated endpoint.
// Only small echo packets use the data path. Issuance stays on loopback.
func dynamicExchange(t *testing.T, cfg tr.Config, backupPassword string, barrier func(string, string) error) (nodeResult, error) {
	result := nodeResult{Trial: 1, Mode: "single", Fault: "rotation"}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	addr, user, password := cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword
	var requests, reserves atomic.Int32
	token := rand.Text()
	issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		name, secret, ttl := user, password, 6
		switch r.URL.Path {
		case "/primary":
			if requests.Add(1) > 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
		case "/backup":
			reserves.Add(1)
			name, secret, ttl = "backup", backupPassword, 60
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"username":%q,"password":%q,"relays":[%q],"ttl":%d}`, name, secret, addr, ttl)
	}))
	defer issuer.Close()
	sources := map[string]provider.Fetcher{}
	for _, id := range []string{"primary", "backup"} {
		fetch, err := httpturn.New(httpturn.Options{
			Endpoint: issuer.URL + "/" + id, Client: issuer.Client(), BearerToken: token,
			AllowedRelays: []string{addr},
		})
		if err != nil {
			return result, err
		}
		sources[id] = fetch
	}
	manager, err := provider.NewManager(sources)
	if err != nil {
		return result, err
	}
	expiry := make(chan time.Time, 1)
	cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword = "", "", ""
	cfg.Sources = []string{"primary"}
	cfg.TURNFallbacks = []tr.TURNEndpoint{{Source: "backup", Transport: tr.TransportUDP}}
	cfg.Fetcher = func(ctx context.Context, id string) (provider.Credential, error) {
		c, err := manager.Fetch(ctx, id)
		if id == "primary" && err == nil {
			select {
			case expiry <- c.ExpiresAt:
			default:
			}
		}
		return c, err
	}
	d, err := tr.New(cfg)
	if err != nil {
		return result, err
	}
	defer d.Close()
	if err := d.Start(ctx); err != nil {
		return result, err
	}
	ready, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if err := d.WaitReady(ready, 1); err != nil {
		return result, err
	}
	var end time.Time
	select {
	case end = <-expiry:
	default:
		return result, errors.New("initial TURN account unavailable")
	}
	c, err := kcp.DialKCP(ctx, xnet.DestinationFromAddr(d.ServerAddr()), &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(), FinalMask: ClientWithRecovery(d),
	})
	if err != nil {
		return result, err
	}
	defer c.(*kcp.Connection).SetState(kcp.StateTerminated)
	if _, err := result.echo(c, 64, end); err != nil {
		return result, fmt.Errorf("initial echo: %w", err)
	}
	if err := barrier("start", ""); err != nil {
		return result, err
	}
	result.Before = d.Stats().Restarts
	if result.Before != 0 {
		return result, errors.New("unexpected restart during setup")
	}

	// A reply crossing expiry may still belong to the old route. Require a
	// fresh request started after the worker activated the backup.
	var slowest time.Duration
	for {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		st := d.Stats()
		if st.Restarts > 1 {
			return result, errors.New("unexpected additional worker restart")
		}
		fresh := st.Active == 1 && st.Restarts == 1
		elapsed, err := result.echo(c, 128, end.Add(nodeLimit))
		if err != nil {
			return result, fmt.Errorf("rotation echo: %w", err)
		}
		slowest = max(slowest, elapsed)
		if fresh {
			result.Recovery = time.Since(end).Seconds() * 1e3
			result.FaultElapsed = slowest.Seconds() * 1e3
			break
		}
		if time.Now().Before(end) && len(result.RTT) < 5 {
			result.RTT = append(result.RTT, elapsed.Seconds()*1e3)
		}
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := result.echo(c, 256, end.Add(nodeLimit)); err != nil {
		return result, fmt.Errorf("final echo: %w", err)
	}
	st := d.Stats()
	result.After = st.Restarts
	if requests.Load() != 2 || reserves.Load() != 1 || st.RefreshPausedUntil.IsZero() || st.Restarts != 1 || st.Active != 1 || result.Recovery < 0 {
		return result, errors.New("unexpected account rotation or worker count")
	}
	if err := barrier("preclose", ""); err != nil {
		return result, err
	}
	return result, nil
}

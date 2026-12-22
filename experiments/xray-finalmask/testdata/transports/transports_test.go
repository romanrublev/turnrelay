package finalmask

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

type measurement struct {
	Trial      int              `json:"trial"`
	Arm        string           `json:"arm"`
	From       tr.TURNTransport `json:"from"`
	To         tr.TURNTransport `json:"to"`
	RTT        []float64        `json:"rtt_ms"`
	Mbps       float64          `json:"mbps"`
	RecoveryMS float64          `json:"recovery_ms"`
	Restarts   int              `json:"restarts"`
}

type route struct {
	server *turntest.Server
	kind   tr.TURNTransport
	tls    *tr.TLSOptions
}

func startRoute(t *testing.T, kind tr.TURNTransport) route {
	t.Helper()
	switch kind {
	case tr.TransportUDP:
		return route{server: turntest.Start(t), kind: kind}
	case tr.TransportTCP:
		return route{server: turntest.StartTCP(t), kind: kind}
	case tr.TransportTLS:
		s, roots := turntest.StartTLS(t)
		return route{server: s, kind: kind, tls: &tr.TLSOptions{RootCAs: roots}}
	default:
		t.Fatal("unknown transport", kind)
		return route{}
	}
}

func TestTransports(t *testing.T) {
	trial, err := strconv.Atoi(os.Getenv("TRIAL"))
	if err != nil || trial < 1 {
		t.Fatal("invalid trial number")
	}
	out := os.NewFile(3, "measurements")
	defer out.Close()
	enc := json.NewEncoder(out)
	for _, arm := range []struct {
		name  string
		kinds []tr.TURNTransport
	}{
		{"udp", []tr.TURNTransport{tr.TransportUDP}},
		{"tcp", []tr.TURNTransport{tr.TransportTCP}},
		{"tls", []tr.TURNTransport{tr.TransportTLS}},
		{"mixed", []tr.TURNTransport{tr.TransportUDP, tr.TransportTCP, tr.TransportTLS}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			var routes []route
			for _, kind := range arm.kinds {
				routes = append(routes, startRoute(t, kind))
			}
			first := routes[0]
			cfg := tr.Config{TURNTransport: first.kind, TURNTLS: first.tls}
			for _, r := range routes[1:] {
				s := r.server
				cfg.TURNFallbacks = append(cfg.TURNFallbacks, tr.TURNEndpoint{
					Server: s.Addr(), Username: s.Username, Password: s.Password, Transport: r.kind, TLS: r.tls,
				})
			}
			// The mixed plan is cyclic. Permit wraparound only in this loopback test.
			cfg.AllowInsecureFallback = arm.name == "mixed"
			f := loopbackWithTURN(t, first.server, cfg, time.Duration(len(routes)+1)*fixtureTimeout)
			f.clientMask = ClientWithRecovery(f.client)
			withMKCP(t, f, func(pair mkcpPair) {
				// Single routes reconnect in place. The mixed arm stops at TLS.
				for from := range max(1, len(routes)-1) {
					to := (from + 1) % len(routes)
					row := measurement{Trial: trial, Arm: arm.name, From: routes[from].kind, To: routes[to].kind}
					row.measure(t, pair, f, routes, from, to)
					if err := enc.Encode(row); err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

func (row *measurement) measure(t *testing.T, pair mkcpPair, f *fixture, routes []route, from, to int) {
	t.Helper()
	for j := range 20 {
		elapsed := pair.exchange(t, 64)
		if j >= 4 {
			row.RTT = append(row.RTT, float64(elapsed)/1e6)
		}
	}
	const block = 256 << 10
	row.Mbps = 2 * block * 8e-6 / pair.exchange(t, block).Seconds()
	checkRoute(t, f, routes, from, from)
	elapsed := pair.restart(t, f, routes[from].server, routes[to].server, false)
	row.RecoveryMS = float64(elapsed) / 1e6
	row.Restarts = checkRoute(t, f, routes, to, from+1)
}

func checkRoute(t *testing.T, f *fixture, routes []route, active, restarts int) int {
	t.Helper()
	st := f.client.Stats()
	if st.Active != 1 || st.Restarts != restarts {
		t.Fatalf("expected one active path after %d restarts, got %+v", restarts, st)
	}
	for i, r := range routes {
		want := 0
		if i == active {
			want = 1
		}
		if n := r.server.Allocations(); n != want {
			t.Fatalf("%s: got %d allocations, want %d", r.kind, n, want)
		}
	}
	return st.Restarts
}

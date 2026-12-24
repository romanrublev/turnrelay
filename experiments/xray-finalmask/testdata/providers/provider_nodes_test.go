package finalmask

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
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

// TestDynamicNodes is built by nodes.py with the local Core replacement.
// Both arms use the same credentials, renewal window and link settings.
func TestDynamicNodes(t *testing.T) {
	role := os.Getenv("NODE_ROLE")
	if os.Getenv("NODE_FAULT") != "rotation" || role != "client" && role != "server" {
		t.Skip("requires isolated rotation nodes")
	}
	ip := relayIP(t, "NODE_TURN")
	addr := netip.MustParseAddr(ip.String())
	l := nodeLab{nodeRoot(t, "/lab"), netip.AddrPortFrom(addr, 4444), netip.AddrPortFrom(addr, 3478)}
	trials := relayInt(t, "NODE_TRIALS", 1)
	mode := os.Getenv("NODE_MODE")
	if mode != "path" && mode != "single" || trials > 100 {
		t.Fatal("invalid node mode or count")
	}
	if role == "server" {
		l.startExitWithOptions(t, trials, mux.ServerOptions{Password: nodePassword, AllocationIdleTimeout: 5 * time.Second, SinglePath: mode == "single"})
		for n := 1; n <= trials; n++ {
			l.rotationRelays(t, n)
		}
		relayWrite(t, fmt.Sprintf("closed-%d", trials), nil)
		if err := l.wait(t.Context(), "stop", 15*time.Second); err != nil {
			t.Fatal(err)
		}
		return
	}
	for n := 1; n <= trials; n++ {
		l.rotationClient(t, n, mode)
	}
}

func (l nodeLab) rotationRelays(t *testing.T, n int) {
	delay := relayInt(t, "NODE_DELAY_MS", 0)
	drop := relayInt(t, "NODE_DROP_EVERY", 0)
	var routes []*relayNode
	for _, port := range []uint16{3478, 3479} {
		r := &relayNode{addr: netip.AddrPortFrom(l.turn.Addr(), port).String(), exit: l.exit.Addr().AsSlice(),
			link: relayLink{delay: time.Duration(delay) * time.Millisecond, dropEvery: drop}}
		r.start(t)
		defer r.close(t)
		routes = append(routes, r)
	}
	if n == 1 {
		relayWrite(t, "ready", nil)
	} else {
		relayWrite(t, fmt.Sprintf("closed-%d", n-1), nil)
	}
	suffix := fmt.Sprintf("-%d", n)
	relayWait(t, "start"+suffix)
	if routes[0].live() != 1 || routes[1].live() != 0 {
		t.Fatal("expected only primary")
	}
	for _, r := range routes {
		r.link.enable(true)
	}
	relayWrite(t, "active"+suffix, nil)
	relayWait(t, "preclose"+suffix)
	if routes[1].live() != 1 {
		t.Error("no backup allocation")
	}
	for _, r := range routes {
		r.link.enable(false)
	}
	relayWrite(t, "sampled"+suffix, nil)
	relayWait(t, "done"+suffix)
	for until := time.Now().Add(4 * time.Second); routes[0].live()+routes[1].live() > 0 && time.Now().Before(until); {
		time.Sleep(10 * time.Millisecond)
	}
	report := map[string]int64{"trial": int64(n), "delay_ms": int64(delay), "drop_every": int64(drop)}
	for _, r := range routes {
		report["created"] += r.created.Load()
		report["deleted"] += r.deleted.Load()
		report["remaining"] += r.live()
		r.link.mu.Lock()
		report["packets"] += int64(r.link.up.packets + r.link.down.packets)
		report["drops"] += int64(r.link.up.drops + r.link.down.drops)
		if r.link.err != nil {
			t.Error(r.link.err)
		}
		r.link.mu.Unlock()
		if r.live() != 0 || r.created.Load() != 1 {
			t.Errorf("created %d remaining %d", r.created.Load(), r.live())
		}
	}
	data, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	relayWrite(t, "relay"+suffix+".json", data)
}

func (l nodeLab) rotationClient(t *testing.T, n int, mode string) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	pin, err := l.ReadFile("pin")
	if err != nil || len(pin) != 32 {
		t.Fatal("missing certificate pin")
	}
	primary := l.turn.String()
	backup := netip.AddrPortFrom(l.turn.Addr(), 3479).String()
	var requests, reserves atomic.Int32
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		address, ttl := primary, 6
		switch r.URL.Path {
		case "/primary":
			if requests.Add(1) > 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
		case "/backup":
			reserves.Add(1)
			address, ttl = backup, 60
		default:
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"username":"user","password":"pass","relays":[%q],"ttl":%d}`, address, ttl)
	}))
	defer service.Close()
	sources := map[string]provider.Fetcher{}
	for name, addr := range map[string]string{"primary": primary, "backup": backup} {
		f, err := httpturn.New(httpturn.Options{Endpoint: service.URL + "/" + name, Client: service.Client(), AllowedRelays: []string{addr}})
		if err != nil {
			t.Fatal(err)
		}
		sources[name] = f
	}
	m, err := provider.NewManager(sources)
	if err != nil {
		t.Fatal(err)
	}
	expiry := make(chan time.Time, 1)
	d, err := tr.New(tr.Config{Server: l.exit, ServerFingerprint: pin, Mode: tr.ModeSRTP, Password: nodePassword, Connections: 1,
		Sources: []string{"primary"}, Fetcher: func(ctx context.Context, id string) (provider.Credential, error) {
			c, err := m.Fetch(ctx, id)
			if id == "primary" && err == nil {
				select {
				case expiry <- c.ExpiresAt:
				default:
				}
			}
			return c, err
		}, TURNFallbacks: []tr.TURNEndpoint{{Source: "backup", Transport: tr.TransportUDP}}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err = d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err = d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var end time.Time
	select {
	case end = <-expiry:
	default:
		t.Fatal("primary credential missing at startup")
	}
	c, err := kcp.DialKCP(ctx, xnet.DestinationFromAddr(d.ServerAddr()), &internet.MemoryStreamConfig{ProtocolSettings: kcp.NewConfig(), FinalMask: ClientWithRecovery(d)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.(*kcp.Connection).SetState(kcp.StateTerminated)
	r := nodeResult{Trial: n, Mode: mode, Fault: "rotation"}
	echo := func(size int) time.Duration {
		elapsed, err := r.echo(c, size, end.Add(nodeLimit))
		if err != nil {
			t.Fatal(err)
		}
		return elapsed
	}
	echo(64)
	if err = l.syncTrial(ctx, n, "start", "active"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		r.RTT = append(r.RTT, echo(128).Seconds()*1e3)
	}
	if !time.Now().Before(end) {
		t.Fatal("baseline exceeded initial lease")
	}
	var slowest time.Duration
	for {
		st := d.Stats()
		if st.Restarts > 1 || time.Now().After(end.Add(nodeLimit)) {
			t.Fatalf("rotation failed: %+v", st)
		}
		fresh := st.Active == 1 && st.Restarts == 1
		slowest = max(slowest, echo(256))
		if fresh {
			r.Recovery = time.Since(end).Seconds() * 1e3
			r.After = st.Restarts
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	r.FaultElapsed = slowest.Seconds() * 1e3
	echo(4096)
	if err = l.checkAccepts(&r); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 2 || reserves.Load() != 1 || d.Stats().Restarts != 1 || d.Stats().RefreshPausedUntil.IsZero() {
		t.Fatal("unexpected issuer requests or reconnect")
	}
	if err = l.syncTrial(ctx, n, "preclose", "sampled"); err != nil {
		t.Fatal(err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	if err = l.syncTrial(ctx, n, "done", "closed"); err != nil {
		t.Fatal(err)
	}
	if err = l.checkAccepts(&r); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	relayWrite(t, fmt.Sprintf("client-%d.json", n), data)
}

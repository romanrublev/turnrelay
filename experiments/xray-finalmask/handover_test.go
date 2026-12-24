package finalmask

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
	"github.com/xtls/xray-core/transport/internet/stat"
)

const fixtureTimeout = 15 * time.Second

type fixture struct {
	ctx                    context.Context
	cancel                 context.CancelFunc
	clientMask, serverMask internet.FinalMask
	dest                   xnet.Destination
	client                 *turnrelay.Dialer
	turn                   *turntest.Server
	server                 *mux.Server
	config                 turnrelay.Config
}

func loopback(t *testing.T) *fixture {
	t.Helper()
	return newLoopback(t, false, fixtureTimeout)
}

func newLoopback(t *testing.T, automatic bool, timeout time.Duration) *fixture {
	t.Helper()
	var config turnrelay.Config
	if automatic {
		config.DialContext = DialWithRecovery
	}
	return loopbackWithTURN(t, turntest.Start(t), config, timeout)
}

func loopbackWithTURN(t *testing.T, turn *turntest.Server, config turnrelay.Config, timeout time.Duration) *fixture {
	t.Helper()
	cert, err := selfsign.GenerateSelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	exit := obfstest.ListenSRTPCert(t, &cert)
	const password = "loopback-only"
	if config.Fetcher == nil {
		config.TURNServer, config.TURNUsername, config.TURNPassword = turn.Addr(), turn.Username, turn.Password
	}
	config.Server, config.ServerFingerprint = exit.Addr().AddrPort(), obfs.CertFingerprint(cert)
	config.Mode, config.Password, config.Connections = turnrelay.ModeSRTP, password, 1
	// The old SRTP path can disappear without a close notification.
	server, mask, err := NewServer(mux.ServerOptions{Password: password, AllocationIdleTimeout: 2 * time.Second}, config.Server)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	f := &fixture{
		ctx: ctx, cancel: cancel, server: server, turn: turn,
		serverMask: mask,
		dest:       xnet.DestinationFromAddr(exit.Addr()), config: config,
	}
	var workers sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		server.Close()
		workers.Wait()
	})
	workers.Go(func() {
		for {
			conn, err := exit.Accept(ctx)
			if err != nil {
				return
			}
			workers.Go(func() {
				if err := server.Handle(ctx, conn); errors.Is(err, mux.ErrAuth) {
					t.Error(err)
				}
			})
		}
	})
	f = f.addClient(t)
	if n := turn.Allocations(); n != 1 {
		t.Fatalf("startup: got %d TURN allocations, want 1", n)
	}
	return f
}

// Each client owns a Dialer and a mask. Clients share one TURN, exit and mux server.
func (f *fixture) addClient(t *testing.T) *fixture {
	t.Helper()
	client, err := turnrelay.New(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	if err := client.Start(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := client.WaitReady(f.ctx, 1); err != nil {
		t.Fatalf("TURN startup: %v (%+v)", err, client.Stats())
	}
	next := *f
	next.client = client
	next.clientMask = Client(client)
	if f.config.Fetcher != nil {
		next.clientMask = ClientWithRecovery(client)
	}
	return &next
}

func TestMKCPHandover(t *testing.T) {
	verifyMKCPRecovery(t, loopback(t), true, 1)
}

type mkcpPair struct {
	client, server net.Conn
	listener       *kcp.Listener
	accepted       <-chan net.Conn
}

func withMKCP(t *testing.T, f *fixture, run func(mkcpPair)) {
	t.Helper()
	config := kcp.NewConfig().(*kcp.Config)
	if config.Mtu > MaxPacket {
		t.Fatalf("mKCP MTU %d exceeds %d", config.Mtu, MaxPacket)
	}
	settings := &internet.MemoryStreamConfig{ProtocolSettings: config, FinalMask: f.serverMask}
	accepted := make(chan net.Conn, 1)
	listener, err := kcp.NewListener(f.ctx, f.dest.Address, f.dest.Port, settings, func(_ context.Context, conn stat.Connection) {
		select {
		case accepted <- conn:
		default:
			t.Error("unexpected mKCP connection")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dial := &internet.MemoryStreamConfig{ProtocolSettings: config, FinalMask: f.clientMask}
	client, err := kcp.DialKCP(f.ctx, f.dest, dial)
	if err != nil {
		t.Fatal(err)
	}
	// End the test sessions immediately instead of waiting for mKCP's
	// asynchronous graceful-close timers after the loopback path goes away.
	defer client.(*kcp.Connection).SetState(kcp.StateTerminated)
	deadline, _ := f.ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte("open")); err != nil {
		t.Fatal(err)
	}
	var server net.Conn
	select {
	case server = <-accepted:
	case <-f.ctx.Done():
		t.Fatalf("mKCP accept: %v (%+v)", f.ctx.Err(), f.client.Stats())
	}
	defer server.(*kcp.Connection).SetState(kcp.StateTerminated)
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	checkBytes(t, server, []byte("open"))
	run(mkcpPair{client, server, listener, accepted})
}

func verifyMKCPRecovery(t *testing.T, f *fixture, signal bool, cycles int) {
	t.Helper()
	withMKCP(t, f, func(pair mkcpPair) {
		pair.exchange(t, 32<<10)
		for cycle := 1; cycle <= cycles; cycle++ {
			elapsed := pair.restart(t, f, f.turn, f.turn, signal)
			t.Logf("restart %d/%d: verified 32 KiB each way in %s, allocations 1 -> 0 -> 1, one mKCP stream", cycle, cycles, elapsed)
		}
	})
}

func (p mkcpPair) restart(t *testing.T, f *fixture, old, next *turntest.Server, signal bool) time.Duration {
	t.Helper()
	// Keep every restart bounded even when the fixture spans multiple cycles.
	deadline, _ := f.ctx.Deadline()
	until := time.Now().Add(fixtureTimeout)
	if until.After(deadline) {
		until = deadline
	}
	for _, conn := range []net.Conn{p.client, p.server} {
		if err := conn.SetDeadline(until); err != nil {
			t.Fatal(err)
		}
	}
	before := f.client.Stats().Restarts
	start := time.Now()
	old.Restart(t)
	if n := old.Allocations(); n != 0 {
		t.Fatalf("after TURN restart: got %d allocations, want 0", n)
	}
	if signal {
		f.client.Handover("loopback TURN restart")
	}
	// Submit data on the original endpoints without waiting for readiness.
	p.exchange(t, 32<<10)
	elapsed := time.Since(start)
	if n := next.Allocations(); n != 1 || f.client.Stats().Restarts != before+1 {
		t.Fatalf("expected one replacement TURN allocation, got %d (%+v)", n, f.client.Stats())
	}
	if p.listener.ActiveConnections() != 1 || len(p.accepted) != 0 {
		t.Fatalf("expected the original mKCP stream only, got %d active", p.listener.ActiveConnections())
	}
	return elapsed
}

func (p mkcpPair) exchange(t *testing.T, size int) time.Duration {
	t.Helper()
	up, down := make([]byte, size), make([]byte, size)
	rand.Read(up)
	rand.Read(down)
	start := time.Now()
	send := func(src, dst net.Conn, data []byte) {
		t.Helper()
		if n, err := src.Write(data); err != nil || n != size {
			t.Fatalf("mKCP write: %d bytes, %v", n, err)
		}
		checkBytes(t, dst, data)
	}
	send(p.client, p.server, up)
	send(p.server, p.client, down)
	return time.Since(start)
}

func checkBytes(t *testing.T, r io.Reader, want []byte) {
	t.Helper()
	got := make([]byte, len(want))
	if n, err := io.ReadFull(r, got); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("mKCP integrity failure after %d/%d bytes: %v", n, len(want), err)
	}
}

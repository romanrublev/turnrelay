package finalmask

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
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

func closeFixture(t *testing.T, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Errorf("closing %T: %v", c, err)
	}
}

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
		closeFixture(t, server)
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
	t.Cleanup(func() { closeFixture(t, client) })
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

// Xray reads synchronously until the first error. Observe that final read
// before removing conversation IDs so a late ACK cannot create a new stream.
type observedMask struct {
	serverMask
	pc      net.PacketConn
	stopped chan error
}

func (m *observedMask) WrapPacketConnServer(ctx context.Context, base net.PacketConn) (net.PacketConn, error) {
	pc, err := m.serverMask.WrapPacketConnServer(ctx, base)
	if err != nil {
		return nil, err
	}
	m.pc, m.stopped = pc, make(chan error, 1)
	return observedReader{pc, m.stopped}, nil
}

type observedReader struct {
	net.PacketConn
	stopped chan<- error
}

func (r observedReader) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := r.PacketConn.ReadFrom(p)
	if err != nil {
		r.stopped <- err
	}
	return n, addr, err
}

func (m *observedMask) stopReading(ctx context.Context) (stopped bool, err error) {
	// Each mux PacketConn has its own read deadline. Leave writes open
	// until SetState has waited for any in-flight mKCP flush to finish.
	if err = m.pc.SetReadDeadline(time.Now()); err != nil {
		err = errors.Join(err, m.pc.Close())
	}
	select {
	case readErr := <-m.stopped:
		if !errors.Is(readErr, os.ErrDeadlineExceeded) {
			err = errors.Join(err, readErr)
		}
		return true, err
	case <-ctx.Done():
		return false, errors.Join(err, ctx.Err(), m.pc.Close())
	}
}

type mkcpListener struct {
	*kcp.Listener
	mask    observedMask
	streams []*kcp.Connection
	closing bool
}

func newMKCPListener(t *testing.T, ctx context.Context, mask serverMask, accept func(net.Conn, int)) *mkcpListener {
	t.Helper()
	l := &mkcpListener{mask: observedMask{serverMask: mask}}
	cfg := &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(),
		FinalMask:        internet.NewFinalMask(nil, []internet.UDPMask{&l.mask}, nil),
	}
	dest := xnet.DestinationFromAddr(net.UDPAddrFromAddrPort(mask.local))
	listener, err := kcp.NewListener(ctx, dest.Address, dest.Port, cfg, func(_ context.Context, c stat.Connection) {
		if l.closing {
			terminateMKCP(c)
			return
		}
		// Track even unexpected accepts until the reader has stopped.
		l.streams = append(l.streams, c.(*kcp.Connection))
		accept(c, len(l.streams))
	})
	if err != nil {
		t.Fatal(err)
	}
	l.Listener = listener
	return l
}

func (f *fixture) listenMKCP(t *testing.T, count int) (*mkcpListener, <-chan net.Conn) {
	t.Helper()
	accepted := make(chan net.Conn, count)
	listener := newMKCPListener(t, f.ctx, serverMask{f.server, f.config.Server}, func(conn net.Conn, _ int) {
		select {
		case accepted <- conn:
		default:
			t.Error("unexpected mKCP connection")
		}
	})
	return listener, accepted
}

func terminateMKCP(c net.Conn) {
	conn := c.(*kcp.Connection)
	if conn.State() != kcp.StateTerminated {
		conn.SetState(kcp.StateTerminated)
	}
}

func (l *mkcpListener) shutdown(t *testing.T, wait func()) int {
	t.Helper()
	// Tests may already have timed out, and t.Context is canceled before Cleanup.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	n, err := l.drain(ctx, wait)
	if err != nil {
		t.Errorf("stopping mKCP listener: %v", err)
	}
	return n
}

func (l *mkcpListener) drain(ctx context.Context, wait func()) (int, error) {
	stopped, err := l.mask.stopReading(ctx)
	if !stopped {
		// Xray's OnReceive holds the listener lock around the callback. A
		// packet read just before forced close must not start a late echo.
		l.Lock()
		l.closing = true
		l.Unlock()
	}
	n := len(l.streams)
	done := make(chan struct{})
	go func() {
		// Terminate releases Xray's receive buffers. Even on a timeout
		// those buffers must outlive the echo's last Read.
		if wait != nil {
			wait()
		}
		for _, c := range l.streams {
			terminateMKCP(c)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return n, errors.Join(err, fmt.Errorf("joining mKCP workers: %w", ctx.Err()), l.mask.pc.Close())
	}
	if !stopped {
		return n, err
	}
	// SetState schedules Terminate asynchronously. Listener.Close would
	// call it a second time on any stream still awaiting removal.
	for l.ActiveConnections() != 0 {
		select {
		case <-ctx.Done():
			return n, errors.Join(err, fmt.Errorf("%d mKCP streams still active: %w", l.ActiveConnections(), ctx.Err()), l.mask.pc.Close())
		case <-time.After(5 * time.Millisecond):
		}
	}
	return n, errors.Join(err, l.Close())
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
	listener, accepted := f.listenMKCP(t, 1)
	defer func() {
		listener.shutdown(t, nil)
		if n := len(accepted); n != 0 {
			t.Errorf("%d unexpected mKCP connections left in accept queue", n)
		}
	}()
	dial := &internet.MemoryStreamConfig{ProtocolSettings: config, FinalMask: f.clientMask}
	client, err := kcp.DialKCP(f.ctx, f.dest, dial)
	if err != nil {
		t.Fatal(err)
	}
	// End the test sessions immediately instead of waiting for mKCP's
	// asynchronous graceful-close timers after the loopback path goes away.
	defer terminateMKCP(client)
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
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	checkBytes(t, server, []byte("open"))
	run(mkcpPair{client, server, listener.Listener, accepted})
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

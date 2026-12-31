package finalmask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
)

func clientCount(t *testing.T) int {
	t.Helper()
	n := 3
	if raw, set := os.LookupEnv("FINALMASK_CLIENTS"); set {
		var err error
		n, err = strconv.Atoi(raw)
		if err != nil || n < 1 || n > MaxPeers {
			t.Fatalf("FINALMASK_CLIENTS must be in [1,%d]", MaxPeers)
		}
	}
	return n
}

func TestMKCPMultiClient(t *testing.T) {
	runMultiClient(t, loopback(t), clientCount(t), false)
}

func TestMKCPMultiClientAuto(t *testing.T) {
	runMultiClient(t, autoLoopback(t), clientCount(t), true)
}

func TestMKCPStopReadingKeepsWrites(t *testing.T) {
	f := loopback(t)
	mask := observedMask{serverMask: serverMask{f.server, f.config.Server}}
	server, err := mask.WrapPacketConnServer(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture(t, server)
	client, err := f.clientMask.DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture(t, client)
	deadline, _ := f.ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := server.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	want := []byte("outstanding segment")
	if n, err := client.Write(want); err != nil || n != len(want) {
		t.Fatalf("client write: %d bytes, %v", n, err)
	}
	buf := make([]byte, MaxPacket)
	n, peer, err := server.ReadFrom(buf)
	if err != nil || !bytes.Equal(buf[:n], want) {
		t.Fatalf("server read: %d bytes, %v", n, err)
	}

	// A flush already in progress can write after Xray's final ReadFrom.
	go server.ReadFrom(buf)
	if _, err := mask.stopReading(f.ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := server.WriteTo(want, peer); err != nil || n != len(want) {
		t.Fatalf("write after final read: %d bytes, %v", n, err)
	}
	checkBytes(t, client, want)
}

type idleListener struct {
	*mkcpListener
	wait    func()
	drained bool
}

func (l *idleListener) stop(ctx context.Context) (int, error) {
	l.drained = true
	return l.drain(ctx, l.wait)
}

// A ping opens a real Xray stream without leaving unacknowledged payloads.
func idleMKCPStream(t *testing.T, f *fixture) (*idleListener, *kcp.Connection) {
	t.Helper()
	listener, accepted := f.listenMKCP(t, 1)
	idle := &idleListener{mkcpListener: listener}
	t.Cleanup(func() {
		if !idle.drained {
			listener.shutdown(t, idle.wait)
		}
	})
	client, err := f.clientMask.DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture(t, client)
	ping := kcp.CmdOnlySegment{Conv: 1, Cmd: kcp.CommandPing}
	b := make([]byte, ping.ByteSize())
	ping.Serialize(b)
	if n, err := client.Write(b); err != nil || n != len(b) {
		t.Fatalf("ping: %d bytes, %v", n, err)
	}
	select {
	case c := <-accepted:
		return idle, c.(*kcp.Connection)
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
		return nil, nil
	}
}

func TestMKCPListenerReadFailure(t *testing.T) {
	f := loopback(t)
	listener, stream := idleMKCPStream(t, f)
	closeFixture(t, listener.mask.pc)
	n, err := listener.stop(f.ctx)
	if !errors.Is(err, net.ErrClosed) || n != 1 || stream.State() != kcp.StateTerminated || listener.ActiveConnections() != 0 {
		t.Fatalf("stopped %d streams, state=%d active=%d error=%v", n, stream.State(), listener.ActiveConnections(), err)
	}
}

type echoReader struct {
	net.Conn
	reading chan struct{}
}

func (r echoReader) Read(b []byte) (int, error) {
	select {
	case r.reading <- struct{}{}:
	default:
	}
	return r.Conn.Read(b)
}

func TestMKCPCancelEcho(t *testing.T) {
	f := loopback(t)
	listener, stream := idleMKCPStream(t, f)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	r := echoReader{stream, make(chan struct{}, 1)}
	done := make(chan struct{})
	listener.wait = func() {
		<-done
		if state := stream.State(); state != kcp.StateActive {
			t.Errorf("connection released before echo returned: state=%d", state)
		}
	}
	go func() {
		defer close(done)
		echoMKCP(t, ctx, r)
	}()
	select {
	case <-r.reading:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	cancel()
	n, err := listener.stop(f.ctx)
	if err != nil || n != 1 || stream.State() != kcp.StateTerminated || listener.ActiveConnections() != 0 {
		t.Fatalf("stopped %d streams, state=%d active=%d error=%v", n, stream.State(), listener.ActiveConnections(), err)
	}
}

type streamPair struct {
	f              *fixture
	client, server net.Conn
	restarts       int
}

func runMultiClient(t *testing.T, f *fixture, count int, restartTURN bool) {
	t.Helper()
	started := time.Now()
	listener, accepted := f.listenMKCP(t, count)
	pairs := make([]streamPair, count)
	closeStreams := sync.OnceFunc(func() {
		if got := listener.shutdown(t, nil); got != count {
			t.Errorf("accepted %d mKCP streams, want %d", got, count)
		}
		for _, pair := range pairs {
			if pair.client != nil {
				terminateMKCP(pair.client)
				closeFixture(t, pair.f.client)
			}
		}
	})
	defer closeStreams()
	deadline, _ := f.ctx.Deadline()
	peers := make(map[string]bool)
	openUS := make([]int64, count)

	// Open sequentially so each accepted stream can be checked against the
	// expected client before any concurrent writes. TURN is already ready.
	for i := range pairs {
		p := &pairs[i]
		p.f = f
		if i > 0 {
			p.f = f.addClient(t)
		}
		cfg := &internet.MemoryStreamConfig{ProtocolSettings: kcp.NewConfig(), FinalMask: p.f.clientMask}
		begin := time.Now()
		var err error
		p.client, err = kcp.DialKCP(f.ctx, f.dest, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		tag := []byte(fmt.Sprintf("open-%03d", i))
		if _, err := p.client.Write(tag); err != nil {
			t.Fatal(err)
		}
		select {
		case p.server = <-accepted:
		case <-f.ctx.Done():
			t.Fatalf("client %d accept: %v", i, f.ctx.Err())
		}
		if err := p.server.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		checkBytes(t, p.server, tag)
		openUS[i] = time.Since(begin).Microseconds()
		peer := logicalPeer(t, p.server.RemoteAddr()).String()
		if peers[peer] {
			t.Fatalf("client %d shares peer %s", i, peer)
		}
		peers[peer] = true
		p.restarts = p.f.client.Stats().Restarts
	}

	ready := f.turn.Allocations()
	if ready != count || listener.ActiveConnections() != count {
		t.Fatalf("expected %d clients, got %d allocations and %d streams", count, ready, listener.ActiveConnections())
	}
	goroutines := runtime.NumGoroutine()
	begin := time.Now()
	transferAll(t, pairs, 0)
	transferUS := time.Since(begin).Microseconds()

	begin = time.Now()
	if restartTURN {
		f.turn.Restart(t)
	} else {
		f.client.Handover("replace first client only")
	}
	transferAll(t, pairs, 1)
	handoverUS := time.Since(begin).Microseconds()
	for i, p := range pairs {
		stats := p.f.client.Stats()
		if (stats.Restarts > p.restarts) != (restartTURN || i == 0) || stats.Active != 1 {
			t.Fatalf("client %d unexpected worker state, previous restarts %d: %+v", i, p.restarts, stats)
		}
	}
	after, active := f.turn.Allocations(), listener.ActiveConnections()
	if after != count || active != count || len(accepted) != 0 {
		t.Fatalf("expected %d original streams, got %d allocations, %d streams, %d extra accepts", count, after, active, len(accepted))
	}

	closeStreams()
	// Xray's Terminate and Pion's allocation deletion are asynchronous.
	for listener.ActiveConnections() != 0 || f.turn.Allocations() != 0 {
		select {
		case <-f.ctx.Done():
			t.Fatalf("cleanup: %d active streams, %d TURN allocations", listener.ActiveConnections(), f.turn.Allocations())
		case <-time.After(5 * time.Millisecond):
		}
	}
	report, err := json.Marshal(map[string]any{
		"clients": count, "restart_turn": restartTURN, "open_us": openUS, "goroutines_ready": goroutines,
		"transfer_bytes": 2 * count * transferSize, "transfer_us": transferUS, "handover_us": handoverUS,
		"allocations_ready": ready, "allocations_after": after, "streams_after": active,
		"allocations_closed": f.turn.Allocations(), "streams_closed": listener.ActiveConnections(),
		"elapsed_us": time.Since(started).Microseconds(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("FINALMASK_SCALE %s", report)
}

const transferSize = 8 * 1024

func transferAll(t *testing.T, pairs []streamPair, round byte) {
	t.Helper()
	var wg sync.WaitGroup
	for i, p := range pairs {
		wg.Go(func() {
			for dir, endpoints := range [][2]net.Conn{{p.client, p.server}, {p.server, p.client}} {
				tag := []byte{byte(i), round, byte(dir), 0xff}
				want := bytes.Repeat(tag, transferSize/len(tag))
				if n, err := endpoints[0].Write(want); err != nil || n != len(want) {
					t.Errorf("client %d round %d direction %d: wrote %d bytes: %v", i, round, dir, n, err)
					return
				}
				got := make([]byte, len(want))
				if n, err := io.ReadFull(endpoints[1], got); err != nil || !bytes.Equal(got, want) {
					t.Errorf("client %d round %d direction %d: integrity failure after %d bytes: %v", i, round, dir, n, err)
					return
				}
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.FailNow()
	}
}

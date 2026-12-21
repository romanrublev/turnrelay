package finalmask

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/xtls/xray-core/transport/internet/stat"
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

// Xray's listener reads synchronously until the first error. Observe that
// final read to know no packet can recreate a stream during teardown.
type observedMask struct {
	serverMask
	stopped chan struct{}
}

func (m observedMask) WrapPacketConnServer(ctx context.Context, base net.PacketConn) (net.PacketConn, error) {
	pc, err := m.serverMask.WrapPacketConnServer(ctx, base)
	if err != nil {
		return nil, err
	}
	return observedReader{pc, m.stopped}, nil
}

type observedReader struct {
	net.PacketConn
	stopped chan struct{}
}

func (r observedReader) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := r.PacketConn.ReadFrom(p)
	if err != nil {
		close(r.stopped)
	}
	return n, addr, err
}

type streamPair struct {
	f              *fixture
	client, server net.Conn
	restarts       int
}

func runMultiClient(t *testing.T, f *fixture, count int, restartTURN bool) {
	t.Helper()
	started := time.Now()
	accepted := make(chan net.Conn, count)
	mask := observedMask{serverMask{f.server, f.config.Server}, make(chan struct{})}
	settings := &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(),
		FinalMask:        internet.NewFinalMask(nil, []internet.UDPMask{mask}, nil),
	}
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

	pairs := make([]streamPair, count)
	closeStreams := sync.OnceFunc(func() {
		// Stop packet input before removing conversation IDs. A late ACK
		// for a removed ID would otherwise be accepted as a fresh stream.
		f.server.Close()
		select {
		case <-mask.stopped:
		case <-f.ctx.Done():
			t.Error("listener still reading after mux shutdown")
		}
		for _, pair := range pairs {
			if pair.client != nil {
				pair.client.(*kcp.Connection).SetState(kcp.StateTerminated)
				pair.f.client.Close()
			}
			if pair.server != nil {
				pair.server.(*kcp.Connection).SetState(kcp.StateTerminated)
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

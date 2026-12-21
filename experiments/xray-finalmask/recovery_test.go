package finalmask_test

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"testing/synctest"
	"time"
)

func autoLoopback(t *testing.T) *fixture {
	t.Helper()
	return newLoopback(t, true, fixtureTimeout)
}

// Core v1.0.1 echoes mux probes every second even with idle applications,
// but its supervisor keeps the last worker and zombie expiry takes 120s.
// On this loopback path three seconds of silence at the TURN socket is
// enough to retire it. The next write fails and Core retries with backoff.
const turnSilence = 3 * time.Second

type watchedTURN struct{ net.Conn }

func dialWithRecovery(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	// Wrapping a UDPConn skips Core's buffer tuning. Keep the same sizes.
	if udp, ok := conn.(*net.UDPConn); ok {
		_ = udp.SetReadBuffer(640 * 1024)
		_ = udp.SetWriteBuffer(640 * 1024)
	}
	return watchedTURN{conn}, nil
}

func (c watchedTURN) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(turnSilence)); err != nil {
		_ = c.Close()
		return 0, err
	}
	n, err := c.Conn.Read(p)
	// Pion stops reading on any error. Retire the socket as well so
	// that a write cannot keep succeeding without an inbound reader.
	if err != nil {
		_ = c.Close()
	}
	return n, err
}

func TestMKCPAutoRecovery(t *testing.T) {
	cycles := 1
	if raw := os.Getenv("FINALMASK_RESTARTS"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || n == 0 {
			t.Fatalf("FINALMASK_RESTARTS must be in 1..65535, got %q", raw)
		}
		cycles = int(n)
	}
	f := newLoopback(t, true, time.Duration(cycles)*fixtureTimeout)
	verifyMKCPRecovery(t, f, false, cycles)
}

// Isolate a fully silent path from any UDP errors during a real restart.
func TestAutoRecoverySilence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, peer := net.Pipe()
		defer client.Close()
		defer peer.Close()
		watched := watchedTURN{client}
		start := time.Now()
		if err := watched.SetWriteDeadline(start.Add(2 * turnSilence)); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1)
		_, err := watched.Read(buf)
		if !errors.Is(err, os.ErrDeadlineExceeded) || time.Since(start) != turnSilence {
			t.Fatalf("silent read returned %v after %v", err, time.Since(start))
		}
		if _, err := watched.Write(buf); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("stale socket not closed: %v", err)
		}
	})
}

func TestAutoRecoveryIdle(t *testing.T) {
	f := autoLoopback(t)
	// Leave the application idle past the deadline and the next mux probe.
	select {
	case <-time.After(turnSilence + 2*time.Second):
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	if st := f.client.Stats(); st.Active != 1 || st.Restarts != 0 || f.turn.Allocations() != 1 {
		t.Fatalf("healthy idle path changed: %+v, allocations=%d", st, f.turn.Allocations())
	}
}

func TestAutoRecoveryCancel(t *testing.T) {
	f := autoLoopback(t)
	conn, err := f.mask.DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	f.turn.Restart(t)
	// Cancellation must close the reader without waiting for silence expiry.
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.cancel()
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("read after cancellation: got %v, want net.ErrClosed", err)
	}
	if err := f.client.Close(); err != nil {
		t.Fatal(err)
	}
	if st := f.client.Stats(); st.Active != 0 || st.Connecting != 0 || st.Restarts != 0 {
		t.Fatalf("unexpected worker activity on cancellation: %+v", st)
	}
}

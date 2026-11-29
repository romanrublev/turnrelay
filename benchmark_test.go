package turnrelay_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

// A one-worker local reference path, independent of application or engine.
func loopback(t testing.TB) net.Conn { return localSession(t, true) }

func localSession(t testing.TB, udp bool) net.Conn {
	t.Helper()
	_, c := sessionFixture(t, udp, nil)
	return c
}

func sessionFixture(t testing.TB, udp bool, configure func(*turnrelay.Config)) (*turnrelay.Dialer, net.Conn) {
	t.Helper()
	cert, err := obfs.GenerateServerCert()
	if err != nil {
		t.Fatal(err)
	}
	l, err := obfs.Listen(obfs.ModeSRTP, "127.0.0.1:0", obfs.ListenOptions{Cert: &cert})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	cfg := turnrelay.Config{TURNUDP: &udp, Provider: "static",
		Server: l.Addr().(*net.UDPAddr).AddrPort(), ServerFingerprint: obfs.CertFingerprint(cert), Connections: 1, Password: "loopback"}
	if configure != nil {
		configure(&cfg)
	}
	if cfg.TURNServer == "" {
		start := turntest.Start
		if !udp {
			start = turntest.StartTCP
		}
		ts := start(t)
		cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword = ts.Addr(), ts.Username, ts.Password
	}
	s := mux.NewServer(mux.ServerOptions{Password: cfg.Password})
	t.Cleanup(func() { s.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		for {
			c, err := l.Accept(ctx)
			if err != nil {
				return
			}
			go func() { _ = s.Handle(ctx, c) }()
		}
	}()
	pc := s.PacketConn()
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if _, err := pc.WriteTo(buf[:n], from); err != nil {
				return
			}
		}
	}()
	d, err := turnrelay.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ready, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if err := d.WaitReady(ready, 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.DialContext(ctx, "udp", cfg.Server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return d, c
}

func roundTrip(t testing.TB, c net.Conn, send, recv []byte) {
	if n, err := c.Write(send); err != nil || n != len(send) {
		t.Fatalf("write %d: %v", n, err)
	}
	if n, err := c.Read(recv); err != nil || !bytes.Equal(send, recv[:n]) {
		t.Fatalf("echo mismatch (%d bytes): %v", n, err)
	}
}

func BenchmarkLoopback(b *testing.B) {
	c := loopback(b)
	send, recv := make([]byte, 1200), make([]byte, 2048)
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	b.SetBytes(int64(len(send)))
	b.ReportAllocs()
	// Keep a bounded sample of recent round trips.
	var samples [8192]time.Duration
	i := 0
	for b.Loop() {
		binary.BigEndian.PutUint64(send, uint64(i))
		start := time.Now()
		roundTrip(b, c, send, recv)
		samples[i%len(samples)] = time.Since(start)
		i++
	}
	sorted := samples[:min(i, len(samples))]
	slices.Sort(sorted)
	for label, p := range map[string]int{"p50-us": 50, "p95-us": 95, "p99-us": 99} {
		b.ReportMetric(float64(sorted[(len(sorted)-1)*p/100])/1000, label)
	}
}

// TestSoak is opt-in. A sequence number catches stale replies and duplicates.
func TestSoak(t *testing.T) {
	raw := os.Getenv("TURNRELAY_SOAK")
	if raw == "" {
		t.Skip("set TURNRELAY_SOAK to a duration")
	}
	duration, err := time.ParseDuration(raw)
	if err != nil || duration <= 0 {
		t.Fatal("invalid duration")
	}
	c := loopback(t)
	send, recv := make([]byte, 1200), make([]byte, 2048)
	start := time.Now()
	next := start
	i := uint64(0)
	for time.Since(start) < duration {
		now := time.Now()
		if now.After(next) {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			t.Logf("elapsed=%s echo=%d goroutines=%d heap=%d", now.Sub(start), i, runtime.NumGoroutine(), m.HeapAlloc)
			next = now.Add(min(time.Minute, duration/5))
		}
		if err := c.SetDeadline(now.Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		binary.BigEndian.PutUint64(send, i)
		roundTrip(t, c, send, recv)
		i++
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("verified %d datagrams", i)
}

func TestDatagramContract(t *testing.T) {
	c := loopback(t)
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(mux.EncodeProbe(3)); err != mux.ErrReservedFrame {
		t.Fatalf("reserved: %v", err)
	}
	if _, err := c.Write(make([]byte, turnrelay.MaxPayload+1)); err != mux.ErrDatagramSize {
		t.Fatalf("oversize: %v", err)
	}
	for _, size := range []int{turnrelay.MaxPayload, 1, 1200, 12, 512} {
		send := bytes.Repeat([]byte{byte(size)}, size)
		roundTrip(t, c, send, make([]byte, 2048))
	}
}

func TestPacketOverTCPRelay(t *testing.T) {
	c := localSession(t, false)
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{1, 4, 127, 1200, turnrelay.MaxPayload} {
		roundTrip(t, c, bytes.Repeat([]byte{byte(size)}, size), make([]byte, 2048))
	}
}

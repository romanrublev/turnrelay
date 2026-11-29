package turnrelay_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
)

// Shape large outbound writes after warmup. Keep control traffic and the
// handshake untouched. There is only one outstanding application request.
type shapedUDP struct {
	net.Conn
	active *atomic.Bool
	count  *atomic.Int32
}

func (c *shapedUDP) Write(b []byte) (int, error) {
	if len(b) >= 1200 && c.active.Load() {
		i := c.count.Add(1)
		if i%20 == 0 {
			return len(b), nil
		}
		time.Sleep(time.Duration(1+i%5) * time.Millisecond)
	}
	return c.Conn.Write(b)
}

func TestImpairedPath(t *testing.T) {
	target := os.Getenv("TURNRELAY_LAB")
	if target != "pion" && target != "coturn" {
		t.Skip("use make impairment")
	}
	var enabled atomic.Bool
	var writes atomic.Int32
	d, c := sessionFixture(t, true, func(cfg *tr.Config) {
		if target == "coturn" {
			cfg.TURNServer = "127.0.0.1:3478"
			cfg.TURNUsername = "user"
			cfg.TURNPassword = "pass"
		}
		cfg.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := new(net.Dialer).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &shapedUDP{conn, &enabled, &writes}, nil
		}
	})
	recv := make([]byte, 2048)
	if err := c.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	roundTrip(t, c, []byte("warmup"), recv)
	enabled.Store(true)
	var times []time.Duration
	for i := 1; i <= 100; i++ {
		send := bytes.Repeat([]byte{byte(i)}, 1200)
		begin := time.Now()
		if err := c.SetDeadline(begin.Add(250 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write(send); err != nil {
			t.Fatal(err)
		}
		n, err := c.Read(recv)
		if i%20 == 0 && errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil || !bytes.Equal(send, recv[:n]) {
			t.Fatalf("request %d returned %d bytes, %v", i, n, err)
		}
		times = append(times, time.Since(begin))
	}
	enabled.Store(false)
	if len(times) != 95 || writes.Load() != 100 {
		t.Fatalf("got %d replies for %d shaped writes", len(times), writes.Load())
	}
	slices.Sort(times)
	t.Logf("%s 95/100 replies, 5 deliberate drops, p50=%v p95=%v p99=%v", target, times[47], times[89], times[93])
	initial := d.Stats().Restarts
	begin := time.Now()
	d.Handover("local lab")
	for time.Since(begin) < 10*time.Second {
		st := d.Stats()
		if st.Restarts > initial && st.Active == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := d.Stats(); st.Restarts <= initial || st.Active != 1 {
		t.Fatal("worker never restarted")
	}
	// A departed allocation can consume replies until its idle timeout.
	// Record time to first verified reply, including the handover and retries.
	for i := 1; i <= 20; i++ {
		payload := []byte{0x75, byte(i)}
		if err := c.SetDeadline(time.Now().Add(250 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		n, err := c.Read(recv)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil || !bytes.Equal(recv[:n], payload) {
			t.Fatalf("wrong reply after handover: %x %v", recv[:n], err)
		}
		t.Logf("%s first echo after handover=%v attempts=%d", target, time.Since(begin), i)
		return
	}
	t.Fatal("no reply after handover")
}

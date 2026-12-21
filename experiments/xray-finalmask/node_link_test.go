package finalmask

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/stun/v4"
	"github.com/romanrublev/turnrelay/relay"
)

// One shared link per trial. Neither a TURN restart nor opening a fresh client
// socket resets the loss sequence. Up is client -> TURN, down is TURN -> client.
type relayLink struct {
	mu          sync.Mutex
	active      bool
	delay       time.Duration
	dropEvery   int
	pausedUntil time.Time
	up, down    relayDirection
	err         error
}

type relayDirection struct {
	packets, drops, pauseDrops int
}

type relayPacket struct {
	data []byte
	addr net.Addr
	due  time.Time
}

func (l *relayLink) enable(active bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active = active
}

func (l *relayLink) pause(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pausedUntil = time.Now().Add(d)
}

func (l *relayLink) enqueue(queue chan<- relayPacket, dir *relayDirection, b []byte, addr net.Addr) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var due time.Time
	if l.active {
		now := time.Now()
		dir.packets++
		if now.Before(l.pausedUntil) {
			dir.pauseDrops++
			return
		}
		if l.dropEvery != 0 && dir.packets%l.dropEvery == 0 {
			dir.drops++
			return
		}
		due = now.Add(l.delay)
	}
	select {
	case queue <- relayPacket{bytes.Clone(b), addr, due}:
	default:
		l.err = errors.New("TURN shaping queue overflow")
	}
}

// Pion is the only reader. A socket pump timestamps inbound datagrams while
// Pion waits. In the other direction Pion queues writes for one socket writer.
// Both FIFOs wait for absolute delivery times, so a burst costs one delay.
type relaySocket struct {
	net.PacketConn
	link    *relayLink
	in, out chan relayPacket
	stop    chan struct{}
	wg      sync.WaitGroup
}

func relayWrap(pc net.PacketConn, link *relayLink) *relaySocket {
	s := &relaySocket{
		PacketConn: pc, link: link,
		in: make(chan relayPacket, 1024), out: make(chan relayPacket, 1024),
		stop: make(chan struct{}),
	}
	s.wg.Go(func() {
		defer close(s.in)
		buf := make([]byte, 65535)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				s.recordError(err)
				return
			}
			link.enqueue(s.in, &link.up, buf[:n], addr)
		}
	})
	s.wg.Go(func() {
		for {
			p, ok := s.next(s.out, &link.down)
			if !ok {
				return
			}
			if _, err := pc.WriteTo(p.data, p.addr); err != nil {
				s.recordError(err)
			}
		}
	})
	return s
}

func (s *relaySocket) recordError(err error) {
	select {
	case <-s.stop:
	default:
		s.link.mu.Lock()
		s.link.err = err
		s.link.mu.Unlock()
	}
}

func (s *relaySocket) next(queue <-chan relayPacket, dir *relayDirection) (relayPacket, bool) {
	for {
		select {
		case <-s.stop:
			return relayPacket{}, false
		case p, ok := <-queue:
			if !ok {
				return relayPacket{}, false
			}
			if delay := time.Until(p.due); delay > 0 {
				select {
				case <-s.stop:
					return relayPacket{}, false
				case <-time.After(delay):
				}
			}
			// Suppress even in-flight packets when the path goes down.
			s.link.mu.Lock()
			paused := s.link.active && time.Now().Before(s.link.pausedUntil)
			if paused {
				dir.pauseDrops++
			}
			s.link.mu.Unlock()
			if !paused {
				return p, true
			}
		}
	}
}

func (s *relaySocket) ReadFrom(b []byte) (int, net.Addr, error) {
	p, ok := s.next(s.in, &s.link.up)
	if !ok {
		return 0, nil, net.ErrClosed
	}
	return copy(b, p.data), p.addr, nil
}

func (s *relaySocket) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-s.stop:
		return 0, net.ErrClosed
	default:
		s.link.enqueue(s.out, &s.link.down, b, addr)
		return len(b), nil
	}
}

func (s *relaySocket) Close() error {
	close(s.stop)
	err := s.PacketConn.Close()
	s.wg.Wait()
	return err
}

// Emulate control traffic on a live UDP socket after the paired path is lost.
// The return value stops and joins the sender, including on early test failure.
func (s *relaySocket) keepalive(client *net.UDPAddr) func() int {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	done := make(chan struct{})
	attempts := 0
	go func() {
		defer close(done)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.stop:
				return
			case <-ticker.C:
				msg, err := stun.Build(stun.TransactionID, stun.NewType(stun.MethodBinding, stun.ClassIndication))
				if err != nil {
					s.recordError(err)
					return
				}
				attempts++
				if _, err := s.WriteTo(msg.Raw, client); err != nil {
					s.recordError(err)
					return
				}
			}
		}
	}()
	return func() int {
		cancel()
		<-done
		return attempts
	}
}

func TestRelayLinkBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const delay = 30 * time.Millisecond
		link := &relayLink{active: true, delay: delay, dropEvery: 3}
		s := relaySocket{link: link, in: make(chan relayPacket, 4), out: make(chan relayPacket, 4)}
		start := time.Now()
		buf := make([]byte, 1)
		for i := byte(1); i <= 6; i++ {
			buf[0] = i
			link.enqueue(s.in, &link.up, buf, nil)
			_, _ = s.WriteTo(buf, nil)
		}
		for _, want := range []byte{1, 2, 4, 5} {
			n, _, err := s.ReadFrom(buf)
			p, ok := s.next(s.out, &link.down)
			if err != nil || n != 1 || !ok || buf[0] != want || p.data[0] != want || time.Since(start) != delay {
				t.Fatalf("want %d after one delay, got %v, %v in %s, err=%v", want, buf, p.data, time.Since(start), err)
			}
		}
		want := relayDirection{packets: 6, drops: 2}
		if link.up != want || link.down != want || link.err != nil {
			t.Fatalf("up=%+v down=%+v err=%v", link.up, link.down, link.err)
		}
	})
}

func TestRelayLinkPauseAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := &relayLink{active: true, delay: 30 * time.Millisecond}
		s := relaySocket{link: link, out: make(chan relayPacket, 4), stop: make(chan struct{})}
		_, _ = s.WriteTo([]byte("in flight"), nil)
		link.pause(1500 * time.Millisecond)
		_, _ = s.WriteTo([]byte("outage"), nil)
		go func() {
			time.Sleep(1500 * time.Millisecond)
			_, _ = s.WriteTo([]byte("back"), nil)
		}()
		p, ok := s.next(s.out, &link.down)
		if !ok || string(p.data) != "back" || link.down.pauseDrops != 2 {
			t.Fatalf("unexpected delivery %q, drops=%d", p.data, link.down.pauseDrops)
		}
		_, _ = s.WriteTo([]byte("cancel"), nil)
		start := time.Now()
		go func() {
			synctest.Wait()
			close(s.stop)
		}()
		if _, ok := s.next(s.out, &link.down); ok || time.Since(start) != 0 {
			t.Fatal("close did not interrupt a queued packet")
		}
	})
}

func TestRelayLinkRestart(t *testing.T) {
	r := &relayNode{addr: "127.0.0.1:0", exit: net.IPv4(127, 0, 0, 1)}
	r.start(t)
	defer r.close(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	opts := relay.Options{Server: r.addr, Username: "user", Password: "pass", UDP: true}
	waitEmpty := func() {
		t.Helper()
		for r.live() != 0 {
			select {
			case <-ctx.Done():
				t.Fatalf("allocation leaked: %d", r.live())
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	for i := int64(1); i <= 2; i++ {
		a, err := relay.Allocate(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		if r.live() != 1 || r.created.Load() != i {
			_ = a.Close()
			t.Fatalf("allocation %d: created=%d live=%d", i, r.created.Load(), r.live())
		}
		if i == 1 {
			r.close(t)
			r.start(t)
			waitEmpty()
		}
		if err := a.Close(); err != nil {
			t.Fatal(err)
		}
		waitEmpty()
	}
}

func TestRelayLinkKeepalive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const delay = 30 * time.Millisecond
		link := &relayLink{active: true, delay: delay, dropEvery: 2}
		s := relaySocket{link: link, out: make(chan relayPacket, 4)}
		client := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
		start := time.Now()
		stop := s.keepalive(client)
		time.Sleep(1600 * time.Millisecond)
		if sent := stop(); sent != 3 || link.down.drops != 1 || len(s.out) != 2 {
			t.Fatalf("attempts=%d drops=%d queued=%d", sent, link.down.drops, len(s.out))
		}
		for _, elapsed := range []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond} {
			p := <-s.out
			msg := &stun.Message{Raw: p.data}
			if err := msg.Decode(); err != nil || msg.Type != stun.NewType(stun.MethodBinding, stun.ClassIndication) || p.addr != client || p.due.Sub(start) != elapsed+delay {
				t.Fatalf("bad indication: %v %v %v %v", msg.Type, p.addr, p.due.Sub(start), err)
			}
		}
		time.Sleep(time.Second)
		if stop() != 3 || len(s.out) != 0 {
			t.Fatal("send after stop")
		}
	})
}

func TestRelayLinkKeepaliveExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := relaySocket{link: new(relayLink), out: make(chan relayPacket, 64)}
		stop := s.keepalive(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345})
		time.Sleep(22 * time.Second)
		// Expiration and the last tick both occur at 20s.
		if sent := stop(); sent < 39 || sent > 40 {
			t.Fatalf("unexpected attempt count: %d", sent)
		}
	})
}

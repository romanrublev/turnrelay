package exit

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"github.com/xtaci/smux"
)

// Pause one write from the real smux sender. With no keepalive, the first
// write is SYN and the second carries the destination header.
type pausedWriter struct {
	net.Conn
	remaining int
	blocked   chan struct{}
	release   chan struct{}
	closed    chan struct{}
}

func (p *pausedWriter) Write(b []byte) (int, error) {
	p.remaining--
	if p.remaining == 0 {
		close(p.blocked)
		select {
		case <-p.release:
		case <-p.closed:
			return 0, net.ErrClosed
		}
	}
	return p.Conn.Write(b)
}

func (p *pausedWriter) Close() error {
	close(p.closed)
	return p.Conn.Close()
}

func pausedClient(t *testing.T, write int) (*Client, *smux.Session, *pausedWriter) {
	t.Helper()
	left, right := newLossyPair(0, 7)
	c := NewClient(left, right.self, ClientOptions{})
	t.Cleanup(func() { c.Close() })
	a, b := net.Pipe()
	p := &pausedWriter{a, write, make(chan struct{}), make(chan struct{}), make(chan struct{})}
	cfg := smuxConfig()
	cfg.KeepAliveDisabled = true
	var err error
	c.sess, err = smux.Client(p, cfg)
	if err != nil {
		t.Fatal(err)
	}
	server, err := smux.Server(b, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return c, server, p
}

func startPausedDial(t *testing.T, c *Client, ctx context.Context, p *pausedWriter) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		conn, err := c.DialContext(ctx, "tcp", M.ParseSocksaddr("127.0.0.1:80"))
		if conn != nil {
			t.Error("returned a stream from a canceled dial")
		}
		done <- err
	}()
	select {
	case <-p.blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("smux did not reach blocked write")
	}
	return done
}

func checkDialError(t *testing.T, done <-chan error, want error) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, want) {
			t.Fatalf("dial error %v, want %v", err, want)
		}
	case <-time.After(time.Second):
		t.Fatal("dial still waiting on blocked smux writer")
	}
}

func TestClientCancelBlockedOpen(t *testing.T) {
	// Keep an established stream and UDP association alive across cancellation.
	c, server, p := pausedClient(t, 3)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	dest := M.ParseSocksaddr("127.0.0.1:80")
	udp, err := c.ListenPacket(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	live, err := c.DialContext(ctx, "tcp", dest)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := server.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	peer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if addr, err := ReadStreamHeader(peer); err != nil || addr != dest {
		t.Fatalf("header %v, %v", addr, err)
	}
	done := startPausedDial(t, c, ctx, p)
	cancel()
	checkDialError(t, done, context.Canceled)
	if _, err := udp.WriteTo([]byte("dgram"), dest.UDPAddr()); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-c.pipe.(*lossyConn).peer.in:
		if frame[0] != KindUDP {
			t.Fatalf("unexpected datagram kind %d", frame[0])
		}
	case <-time.After(time.Second):
		t.Fatal("UDP stalled behind canceled TCP dial")
	}
	close(p.release)

	server.SetDeadline(time.Now().Add(2 * time.Second))
	late, err := server.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	late.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, err := late.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("late stream received destination or was not closed: n=%d err=%v", n, err)
	}
	late.Close()
	if _, err := live.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := io.ReadFull(peer, b[:]); err != nil || b[0] != 'x' {
		t.Fatalf("existing stream: %q, %v", b, err)
	}
	live.Close()
	peer.Close()
}

func TestClientDeadlineBlockedOpen(t *testing.T) {
	c, _, p := pausedClient(t, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	checkDialError(t, startPausedDial(t, c, ctx, p), context.DeadlineExceeded)
}

func TestClientCancelBlockedHeader(t *testing.T) {
	c, _, p := pausedClient(t, 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := startPausedDial(t, c, ctx, p)
	cancel()
	checkDialError(t, done, context.Canceled)
}

func TestClientCloseBlockedOpen(t *testing.T) {
	c, _, p := pausedClient(t, 1)
	done := startPausedDial(t, c, t.Context(), p)
	c.Close()
	checkDialError(t, done, net.ErrClosed)
}

// Done is evaluated on entry to DialContext's admission select. This signal
// belongs to the waiting caller, unlike the already blocked smux writer.
type admissionContext struct {
	context.Context
	once    sync.Once
	entered chan struct{}
}

func (c *admissionContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestClientBoundedBlockedOpens(t *testing.T) {
	c, _, p := pausedClient(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var pending []<-chan error
	for range maxPendingDials {
		pending = append(pending, startPausedDial(t, c, ctx, p))
	}
	deadline := time.Now().Add(2 * time.Second)
	for c.sess.NumStreams() < maxPendingDials {
		if time.Now().After(deadline) {
			t.Fatalf("only %d opens started", c.sess.NumStreams())
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	for _, done := range pending {
		checkDialError(t, done, context.Canceled)
	}

	// All slots still belong to blocked opens. New callers must be able to
	// time out in the queue, and Close must interrupt workers and waiters.
	queued, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	checkDialError(t, startPausedDial(t, c, queued, p), context.DeadlineExceeded)
	if n := c.sess.NumStreams(); n != maxPendingDials {
		t.Fatalf("canceled dials left %d opens, want %d", n, maxPendingDials)
	}
	waiting := &admissionContext{Context: t.Context(), entered: make(chan struct{})}
	waiter := startPausedDial(t, c, waiting, p)
	select {
	case <-waiting.entered:
	case <-time.After(time.Second):
		t.Fatal("waiter did not reach admission")
	}
	c.Close()
	checkDialError(t, waiter, net.ErrClosed)
}

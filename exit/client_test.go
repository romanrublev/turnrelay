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
)

func newClient(t *testing.T, server net.Addr) *Client {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(pc, server, ClientOptions{Logf: t.Logf})
	t.Cleanup(func() { c.Close() })
	return c
}

func TestClientDialTCP(t *testing.T) {
	echo := tcpEcho(t)
	c := newClient(t, startServer(t, ServerOptions{AllowPrivate: true}))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			conn, err := c.DialContext(ctx, "tcp", M.SocksaddrFromNet(echo))
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			msg := []byte{'m', 's', 'g', byte(i)}
			if _, err := conn.Write(msg); err != nil {
				t.Error(err)
				return
			}
			buf := make([]byte, len(msg))
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != string(msg) {
				t.Errorf("stream %d: %q err %v", i, buf, err)
			}
		}(i)
	}
	wg.Wait()
	if _, err := c.DialContext(ctx, "udp", M.SocksaddrFromNet(echo)); err != ErrNetwork {
		t.Fatalf("udp via DialContext: %v", err)
	}
}

// TestClientSessionAfterCloseErrors guards against session() standing up an
// orphaned KCP/smux pair after Close: once closed, DialContext must fail
// fast with net.ErrClosed instead of creating a session nothing will ever
// tear down.
func TestClientSessionAfterCloseErrors(t *testing.T) {
	echo := tcpEcho(t)
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := startServer(t, ServerOptions{AllowPrivate: true})
	c := NewClient(pc, server, ClientOptions{Logf: t.Logf})
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.DialContext(ctx, "tcp", M.SocksaddrFromNet(echo)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("DialContext after Close: got %v, want net.ErrClosed", err)
	}
}

func TestClientListenPacketAssociations(t *testing.T) {
	echo := udpEcho(t)
	c := newClient(t, startServer(t, ServerOptions{AllowPrivate: true}))
	ctx := context.Background()
	a, err := c.ListenPacket(ctx, M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := c.ListenPacket(ctx, M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, pc := range []net.PacketConn{a, b} {
		if _, err := pc.WriteTo([]byte("dgram"), echo); err != nil {
			t.Fatal(err)
		}
	}
	for name, pc := range map[string]net.PacketConn{"a": a, "b": b} {
		buf := make([]byte, 64)
		_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, from, err := pc.ReadFrom(buf)
		if err != nil || string(buf[:n]) != "dgram" {
			t.Fatalf("%s: %q err %v", name, buf[:n], err)
		}
		if from.String() != echo.String() {
			t.Fatalf("%s: from %s want %s", name, from, echo)
		}
	}
}

func TestAssociationLifetime(t *testing.T) {
	c := newClient(t, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.ListenPacket(ctx, M.Socksaddr{}); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled listen: %v", err)
	}
	a, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if _, err := a.WriteTo([]byte("closed"), c.server); !errors.Is(err, net.ErrClosed) {
		t.Errorf("write after association close: %v", err)
	}
	b, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := c.ListenPacket(t.Context(), M.Socksaddr{}); !errors.Is(err, net.ErrClosed) {
		t.Errorf("listen after client close: %v", err)
	}
	if _, err := b.WriteTo([]byte("closed"), c.server); !errors.Is(err, net.ErrClosed) {
		t.Errorf("write after client close: %v", err)
	}
}

func TestAssociationIDsExhausted(t *testing.T) {
	c := newClient(t, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1})
	// Reserve the entire 16-bit space without allocating 65536 receive queues.
	for i := range 1 << 16 {
		c.assocs[uint16(i)] = nil
	}
	if _, err := c.ListenPacket(t.Context(), M.Socksaddr{}); err == nil {
		t.Fatal("allocated an ID from a full table")
	}
	delete(c.assocs, 10)
	conn, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestClientKCPReplacementKeepsUDP(t *testing.T) {
	c := newClient(t, startServer(t, ServerOptions{AllowPrivate: true}))
	udp, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	tcpDest, udpDest := M.SocksaddrFromNet(tcpEcho(t)), udpEcho(t)
	for round := range 3 {
		msg := []byte{byte(round)}
		if _, err := udp.WriteTo(msg, udpDest); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 1)
		udp.SetReadDeadline(time.Now().Add(2 * time.Second))
		if n, _, err := udp.ReadFrom(buf); err != nil || n != 1 || buf[0] != msg[0] {
			t.Fatalf("round %d UDP echo: n=%d data=%v err=%v", round, n, buf, err)
		}
		conn, err := c.DialContext(t.Context(), "tcp", tcpDest)
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Write(msg); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(conn, buf); err != nil || buf[0] != msg[0] {
			t.Fatalf("round %d TCP echo: %v err=%v", round, buf, err)
		}
		conn.Close()
		retired := c.kcpPipe
		c.sess.Close()
		select {
		case <-retired.done:
		default:
			t.Fatal("KCP session left its FEC reader active")
		}
		if _, err := retired.WriteTo(msg, c.server); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("retired pipe accepted data: %v", err)
		}
	}
}

func TestClientReportsFlowCapacity(t *testing.T) {
	left, right := newLossyPair(0, 7)
	c := NewClient(left, right.self, ClientOptions{})
	defer c.Close()
	a, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	dest := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 53}
	key := flowID(a.(*clientAssoc).id, dest.String())
	for i := range defaultMaxFlows {
		if _, err := c.useq.next(key + uint64(i) + 1); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := a.WriteTo([]byte("overflow"), dest); n != 0 || !errors.Is(err, errFlowCapacity) {
		t.Fatalf("WriteTo at capacity: n=%d err=%v", n, err)
	}
}

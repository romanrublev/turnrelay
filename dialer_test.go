package turnrelay_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func echoVPS(t *testing.T) *obfstest.Server {
	return echoVPSWithHello(t, nil)
}

func echoVPSWithHello(t *testing.T, onFirstHello func([16]byte)) *obfstest.Server {
	t.Helper()
	srv := obfstest.ListenSRTP(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for {
			c, err := srv.Accept(ctx)
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				hello := onFirstHello
				buf := make([]byte, 2048)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					if session, ok := mux.ParseHello(buf[:n]); ok {
						if hello != nil {
							hello(session)
							hello = nil
						}
						continue
					}
					if _, err := c.Write(buf[:n]); err != nil {
						return
					}
				}
			}()
		}
	}()
	return srv
}

func newDialer(t *testing.T) *turnrelay.Dialer {
	ts := turntest.Start(t)
	vps := echoVPS(t)
	d, err := turnrelay.New(turnrelay.Config{
		Sources:     []string{"fixture"},
		Server:      netip.MustParseAddrPort(vps.Addr().String()),
		Connections: 3,
		Mode:        turnrelay.ModeSRTP,
		Logf:        t.Logf,
		Fetcher: func(context.Context, string) (provider.Credential, error) {
			return provider.Credential{Username: ts.Username, Password: ts.Password, Relays: []string{ts.Addr()}, Link: "fixture"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = d.Close() })
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDialContextUDPRoundTrip(t *testing.T) {
	d := newDialer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.DialContext(ctx, "udp", d.ServerAddr().AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 20; i++ {
		msg := []byte{1, byte(i), 2, 3}
		if _, err := c.Write(msg); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 2048)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		n, err := c.Read(buf)
		if err != nil || string(buf[:n]) != string(msg) {
			t.Fatalf("i=%d n=%d err=%v", i, n, err)
		}
	}
	if _, err := d.DialContext(ctx, "tcp", netip.MustParseAddrPort("1.1.1.1:443")); err != turnrelay.ErrTCPUnsupported {
		t.Fatalf("tcp: %v", err)
	}
	st := d.Stats()
	if st.Active < 1 || st.Workers != 3 {
		t.Fatalf("stats %+v", st)
	}
}

func TestListenPacket(t *testing.T) {
	d := newDialer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	pc, err := d.ListenPacket(ctx, netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.WriteTo([]byte("x"), d.ServerAddr()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	_ = pc.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, from, err := pc.ReadFrom(buf)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if from.String() != d.ServerAddr().String() {
		t.Fatalf("from %s", from)
	}
}

func TestConfigValidation(t *testing.T) {
	base := turnrelay.Config{TURNServer: "127.0.0.1:3478", TURNUsername: "u", TURNPassword: "p", Server: netip.MustParseAddrPort("203.0.113.5:56004")}
	cases := map[string]func(*turnrelay.Config){
		"bad relay":       func(c *turnrelay.Config) { c.TURNServer = ":0" },
		"bad fingerprint": func(c *turnrelay.Config) { c.ServerFingerprint = []byte{1} },
		"unspecified":     func(c *turnrelay.Config) { c.Server = netip.MustParseAddrPort("0.0.0.0:123") },
		"mapped zero":     func(c *turnrelay.Config) { c.Server = netip.MustParseAddrPort("[::ffff:0.0.0.0]:123") },
		"zoned zero":      func(c *turnrelay.Config) { c.Server = netip.MustParseAddrPort("[::%lo0]:123") },
		"zoned mapped":    func(c *turnrelay.Config) { c.Server = netip.MustParseAddrPort("[::ffff:127.0.0.1%lo0]:123") },
		"bad provider":    func(c *turnrelay.Config) { c.Provider = "yandex" },
		"static no user":  func(c *turnrelay.Config) { c.TURNUsername = "" },
		"no server":       func(c *turnrelay.Config) { c.Server = netip.AddrPort{} },
		"too many":        func(c *turnrelay.Config) { c.Connections = 61 },
		"wrap no key":     func(c *turnrelay.Config) { c.Mode = turnrelay.ModeWrap },
		"bad mode":        func(c *turnrelay.Config) { c.Mode = "plain" },
	}
	for name, mutate := range cases {
		c := base
		mutate(&c)
		if _, err := turnrelay.New(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := turnrelay.New(base); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	st := turnrelay.Config{Provider: "static", TURNServer: "1.2.3.4:3478", TURNUsername: "u", TURNPassword: "p", Server: base.Server}
	if _, err := turnrelay.New(st); err != nil {
		t.Fatalf("valid static config rejected: %v", err)
	}
}

func TestReadDeadlineInterrupts(t *testing.T) {
	d := newDialer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.DialContext(ctx, "udp", d.ServerAddr().AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	// interrupt parks a Read, then after a short delay calls
	// SetReadDeadline(deadline) from this goroutine and asserts the parked
	// Read wakes up with a timeout error rather than raw context.Canceled.
	interrupt := func(deadline time.Time) {
		t.Helper()
		errCh := make(chan error, 1)
		go func() {
			_, err := c.Read(make([]byte, 16))
			errCh <- err
		}()
		time.Sleep(100 * time.Millisecond)
		if err := c.SetReadDeadline(deadline); err != nil {
			t.Fatalf("SetReadDeadline(%v): %v", deadline, err)
		}
		select {
		case err := <-errCh:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("deadline %v: err = %v, want os.ErrDeadlineExceeded", deadline, err)
			}
			ne, ok := err.(net.Error)
			if !ok || !ne.Timeout() {
				t.Fatalf("deadline %v: err = %v, want a timeout net.Error", deadline, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("deadline %v: Read did not return within 2s", deadline)
		}
	}

	interrupt(time.Now())
	// After clearing the deadline, a Read blocks normally and returns a
	// datagram once one arrives.
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != "hello" {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestConnAfterClose(t *testing.T) {
	d := newDialer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c, err := d.DialContext(ctx, "udp", d.ServerAddr().AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := c.Read(make([]byte, 16)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read after close: %v", err)
	}
	if _, err := c.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write after close: %v", err)
	}
	if err := c.SetReadDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("SetReadDeadline after close: %v", err)
	}
}

func TestExclusiveReader(t *testing.T) {
	d := newDialer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c1, err := d.DialContext(ctx, "udp", d.ServerAddr().AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	defer c1.Close()
	if _, err := d.ListenPacket(ctx, netip.AddrPort{}); !errors.Is(err, turnrelay.ErrInUse) {
		t.Fatalf("concurrent reader: %v", err)
	}
	if err := c1.Close(); err != nil {
		t.Fatal(err)
	}
	c2, err := d.ListenPacket(ctx, netip.AddrPort{})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if _, err = c2.WriteTo([]byte{1}, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1234}); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("wrong destination: %v", err)
	}
}

// newStalledDialer builds a Dialer whose credential fetch never returns, so
// no worker ever comes up and nothing drains the uplink queue. Close still
// works: the fetcher honours ctx, which Dialer.Close cancels.
func newStalledDialer(t *testing.T) *turnrelay.Dialer {
	t.Helper()
	return stalledPeer(t, netip.MustParseAddrPort("127.0.0.1:56004"))
}

func stalledPeer(t *testing.T, peer netip.AddrPort) *turnrelay.Dialer {
	t.Helper()
	d, err := turnrelay.New(turnrelay.Config{
		Sources:     []string{"fixture"},
		Server:      peer,
		Connections: 1,
		Fetcher: func(ctx context.Context, _ string) (provider.Credential, error) {
			<-ctx.Done()
			return provider.Credential{}, ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func TestMappedPeer(t *testing.T) {
	v4 := netip.MustParseAddrPort("127.0.0.1:56004")
	mapped := (&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 56004}).AddrPort()
	for _, peer := range []netip.AddrPort{v4, mapped} {
		t.Run(peer.String(), func(t *testing.T) {
			d := stalledPeer(t, peer)
			if got := d.ServerAddr().AddrPort(); got != v4 {
				t.Errorf("ServerAddr = %v, want %v", got, v4)
			}
			if _, err := d.DialContext(t.Context(), "udp6", peer); !errors.Is(err, turnrelay.ErrPeer) {
				t.Fatalf("udp6: %v", err)
			}
			for _, dest := range []netip.AddrPort{mapped, v4} {
				c, err := d.DialContext(t.Context(), "udp4", dest)
				if err != nil {
					t.Fatalf("udp4 %v: %v", dest, err)
				}
				c.Close()
				pc, err := d.ListenPacket(t.Context(), dest)
				if err != nil {
					t.Fatalf("ListenPacket %v: %v", dest, err)
				}
				if _, err := pc.WriteTo([]byte{1}, net.UDPAddrFromAddrPort(dest)); err != nil {
					t.Fatalf("WriteTo %v: %v", dest, err)
				}
				pc.Close()
			}
			zoned := netip.AddrPortFrom(mapped.Addr().WithZone("lo0"), mapped.Port())
			if _, err := d.ListenPacket(t.Context(), zoned); !errors.Is(err, turnrelay.ErrPeer) {
				t.Fatalf("mapped IP with zone: %v", err)
			}
		})
	}
}

func TestIPv6PeerZone(t *testing.T) {
	peer := netip.MustParseAddrPort("[::1%lo0]:56004")
	d := stalledPeer(t, peer)
	if _, err := d.DialContext(t.Context(), "udp4", peer); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("udp4: %v", err)
	}
	if _, err := d.ListenPacket(t.Context(), netip.MustParseAddrPort("[::1]:56004")); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("missing zone: %v", err)
	}
	c, err := d.DialContext(t.Context(), "udp6", peer)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestDialErrorReturnsNilConn(t *testing.T) {
	d := newStalledDialer(t)
	peer := d.ServerAddr().AddrPort()
	check := func(ctx context.Context, dest netip.AddrPort, want error) {
		t.Helper()
		c, err := d.DialContext(ctx, "udp", dest)
		if c != nil || !errors.Is(err, want) {
			t.Errorf("DialContext returned (%T, %v), want (nil, %v)", c, err, want)
		}
	}
	check(t.Context(), netip.AddrPortFrom(peer.Addr(), peer.Port()+1), turnrelay.ErrPeer)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, peer, context.Canceled)

	pc, err := d.ListenPacket(t.Context(), peer)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	check(t.Context(), peer, turnrelay.ErrInUse)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	check(t.Context(), peer, net.ErrClosed)
}

// TestWriteReleasedByConnClose: a Write parked on the full uplink queue must
// return net.ErrClosed when its own conn is closed, not only when the whole
// Dialer is. wireguard-go closes and re-dials its bind conn on errors; a
// Write that outlived the conn would leak a goroutine per re-dial.
func TestWriteReleasedByConnClose(t *testing.T) {
	d := newStalledDialer(t)
	c, err := d.DialContext(context.Background(), "udp", netip.MustParseAddrPort("127.0.0.1:56004"))
	if err != nil {
		t.Fatal(err)
	}
	filled := make(chan struct{})
	parked := make(chan error, 1)
	go func() {
		for i := 0; i < mux.DefaultUplinkQueue; i++ {
			if _, err := c.Write([]byte{1}); err != nil {
				parked <- err
				return
			}
		}
		close(filled)
		_, err := c.Write([]byte{1}) // queue is full and nobody drains it: parks here
		parked <- err
	}()
	select {
	case <-filled:
	case err := <-parked:
		t.Fatalf("write failed while filling the queue: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("filling the queue did not finish")
	}
	select {
	case err := <-parked:
		t.Fatalf("write did not park on the full queue: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-parked:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("parked Write returned %v, want net.ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("parked Write not released by conn Close within 2s")
	}
}

// TestWriteAfterDialerClose: once the Dialer is closed, Write must return
// net.ErrClosed every time, even though the uplink queue has room. The
// pool used to select at random between the free queue slot and the closed
// signal, so this failed about half the time.
func TestWriteAfterDialerClose(t *testing.T) {
	for i := 0; i < 50; i++ {
		d := newStalledDialer(t)
		c, err := d.DialContext(context.Background(), "udp", netip.MustParseAddrPort("127.0.0.1:56004"))
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < 4; j++ {
			if _, err := c.Write([]byte{1}); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("iteration %d write %d: got %v, want net.ErrClosed", i, j, err)
			}
		}
		_ = c.Close()
	}
}

// TestDialContextHookReachesRelay: Config.DialContext is the socket factory
// for every worker's connection to the TURN relay (what a sing-box outbound
// hands in for detour and bind_interface).
func TestDialContextHookReachesRelay(t *testing.T) {
	ts := turntest.Start(t)
	vps := echoVPS(t)
	var mu sync.Mutex
	var dialed []string
	d, err := turnrelay.New(turnrelay.Config{
		Sources:     []string{"fixture"},
		Server:      netip.MustParseAddrPort(vps.Addr().String()),
		Connections: 2,
		Logf:        t.Logf,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, network+" "+address)
			mu.Unlock()
			var nd net.Dialer
			return nd.DialContext(ctx, network, address)
		},
		Fetcher: func(context.Context, string) (provider.Credential, error) {
			return provider.Credential{Username: ts.Username, Password: ts.Password, Relays: []string{ts.Addr()}, Link: "fixture"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Cleanup(func() { _ = d.Close() })
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.WaitReady(ctx, 2); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := append([]string(nil), dialed...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("DialContext calls = %v, want one per worker", got)
	}
	for _, g := range got {
		if g != "udp "+ts.Addr() {
			t.Fatalf("DialContext call %q, want %q", g, "udp "+ts.Addr())
		}
	}
	c, err := d.DialContext(ctx, "udp", netip.MustParseAddrPort(vps.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("via-hook")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := c.Read(buf)
	if err != nil || string(buf[:n]) != "via-hook" {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestSessionDeadlines(t *testing.T) {
	d := newStalledDialer(t)
	c, err := d.DialContext(t.Context(), "udp", d.ServerAddr().AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < mux.DefaultUplinkQueue; i++ {
		if _, err := c.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 2)
	go func() { _, err := c.Read(make([]byte, 1)); done <- err }()
	go func() { _, err := c.Write([]byte{2}); done <- err }()
	for _, deadline := range []time.Time{time.Now().Add(time.Hour), {}, time.Now().Add(time.Minute)} {
		if err := c.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("premature deadline after reset: %v", err)
		case <-time.After(15 * time.Millisecond):
		}
	}
	if err := c.SetDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-done:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("expected deadline, got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("deadline did not wake blocked operation")
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c.SetWriteDeadline(time.Time{}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("write deadline on closed connection: %v", err)
	}
}

func TestSessionLifetime(t *testing.T) {
	for range 100 {
		d, err := turnrelay.New(turnrelay.Config{Server: netip.MustParseAddrPort("127.0.0.1:1111"), Connections: 1, Fetcher: func(ctx context.Context, _ string) (provider.Credential, error) {
			<-ctx.Done()
			return provider.Credential{}, ctx.Err()
		}})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if err := d.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := d.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		pc, err := d.ListenPacket(ctx, netip.AddrPort{})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		cancel()
		if err = pc.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, _, err = pc.ReadFrom(make([]byte, 8)); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("cancel: %v", err)
		}
		pc.Close()
		d.Close()
		if err = d.Start(t.Context()); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("reopened closed dialer: %v", err)
		}
	}
}

func TestOpenPacketCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := turnrelay.OpenPacket(ctx, turnrelay.Config{
		Server: netip.MustParseAddrPort("127.0.0.1:1111"), Connections: 1,
		Fetcher: func(ctx context.Context, _ string) (provider.Credential, error) {
			cancel()
			<-ctx.Done()
			return provider.Credential{}, ctx.Err()
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("setup: %v", err)
	}
}

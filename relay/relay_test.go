package relay_test

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/pion/stun/v4"
	"github.com/romanrublev/turnrelay/relay"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func TestAllocateAndEcho(t *testing.T) {
	for _, udp := range []bool{true, false} {
		t.Run(fmt.Sprintf("udp=%t", udp), func(t *testing.T) { checkEcho(t, udp) })
	}
}

func checkEcho(t *testing.T, udp bool) {
	start := turntest.Start
	if !udp {
		start = turntest.StartTCP
	}
	ts := start(t)
	checkServerEcho(t, ts, relay.Options{UDP: udp})
}

func checkServerEcho(t *testing.T, ts *turntest.Server, opts relay.Options) {
	t.Helper()
	opts.Server, opts.Username, opts.Password = ts.Addr(), ts.Username, ts.Password
	peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := peer.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = peer.WriteTo(buf[:n], from)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	a, err := relay.Allocate(ctx, opts)
	cancel() // the setup context must not own the live connection
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if ts.Allocations() != 1 {
		t.Fatalf("allocations %d", ts.Allocations())
	}
	// Match the smallest control probe. The TCP leg carries complete
	// framed packets, never a bare four-byte application datagram.
	rc := a.Relayed()
	if _, err := rc.WriteTo([]byte("probe-123456"), peer.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	_ = rc.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, from, err := rc.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "probe-123456" {
		t.Fatalf("echo: n=%d err=%v", n, err)
	}
	if from.String() != peer.LocalAddr().String() {
		t.Fatalf("from %s", from)
	}
}

func TestAllocateAuthAndQuotaErrors(t *testing.T) {
	ts := turntest.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := relay.Allocate(ctx, relay.Options{Server: ts.Addr(), Username: "nobody", Password: "x", UDP: true})
	if !relay.IsAuthError(err) {
		t.Fatalf("want auth error, got %v", err)
	}
	ts.SetQuota(0)
	_, err = relay.Allocate(ctx, relay.Options{Server: ts.Addr(), Username: ts.Username, Password: ts.Password, UDP: true})
	if !relay.IsQuotaError(err) {
		t.Fatalf("want quota error, got %v", err)
	}
	if relay.IsQuotaError(errors.New("boom")) || relay.IsAuthError(nil) {
		t.Fatal("classifier false positive")
	}
}

func TestCanceledAllocation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := relay.Allocate(ctx, relay.Options{Server: "localhost:3478", UDP: true, DialContext: func(context.Context, string, string) (net.Conn, error) {
		t.Fatal("dial after cancellation")
		return nil, nil
	}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestCancelSilentRelay(t *testing.T) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := relay.Allocate(ctx, relay.Options{Server: pc.LocalAddr().String(), UDP: true, Username: "u", Password: "p"})
		result <- err
	}()
	_ = pc.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := pc.ReadFrom(make([]byte, 1500)); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting for silent TURN server")
	}
}

// turnErr builds a *stun.TurnError with the given numeric code, wrapped the
// same way Allocate wraps errors from turn.Client (fmt.Errorf with %w), so
// errors.As has to unwrap it just like it would for a real classifier call.
func turnErr(code stun.ErrorCode) error {
	// Mirror how turn.Client.AllocateWithContext actually returns this: as
	// a plain error interface value (relay.Allocate then wraps whatever it
	// gets back with %w without ever seeing the concrete *stun.TurnError
	// type), so the static type at this call site matches production.
	var err error = &stun.TurnError{
		StunMessageType: stun.NewType(stun.MethodAllocate, stun.ClassErrorResponse),
		ErrorCodeAttr:   stun.ErrorCodeAttribute{Code: code},
	}
	return fmt.Errorf("relay: allocate: %w", err)
}

func TestClassifiers(t *testing.T) {
	cases := []struct {
		name      string
		err       error
		wantQuota bool
		wantAuth  bool
	}{
		{"typed 486 is quota", turnErr(486), true, false},
		{"typed 401 is auth", turnErr(401), false, true},
		{"typed 438 is auth", turnErr(438), false, true},
		{"typed 400 is auth", turnErr(400), false, true},
		{
			"untyped error with 400 in the address is neither",
			errors.New("relay: dial udp: 10.0.0.1:3400: connection refused"),
			false, false,
		},
		{
			"untyped quota response text still matches via the word quota",
			errors.New("Allocate error response (error 486: Allocation Quota Reached)"),
			true, false,
		},
		{"nil is neither", nil, false, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := relay.IsQuotaError(c.err); got != c.wantQuota {
				t.Errorf("IsQuotaError(%v) = %v, want %v", c.err, got, c.wantQuota)
			}
			if got := relay.IsAuthError(c.err); got != c.wantAuth {
				t.Errorf("IsAuthError(%v) = %v, want %v", c.err, got, c.wantAuth)
			}
		})
	}
}

func TestRestartKeepsAddress(t *testing.T) {
	for _, transport := range []relay.Transport{relay.TransportUDP, relay.TransportTCP, relay.TransportTLS} {
		t.Run(string(transport), func(t *testing.T) {
			checkRestart(t, transport)
		})
	}
}

func checkRestart(t *testing.T, transport relay.Transport) {
	opts := relay.Options{Transport: transport, UDP: transport == relay.TransportTCP}
	var ts *turntest.Server
	var roots *x509.CertPool
	switch transport {
	case relay.TransportUDP:
		ts = turntest.Start(t)
	case relay.TransportTCP:
		ts = turntest.StartTCP(t)
	case relay.TransportTLS:
		ts, roots = turntest.StartTLS(t)
		opts.TLS = &relay.TLSOptions{RootCAs: roots}
	}

	addr := ts.Addr()
	opts.Server, opts.Username, opts.Password = addr, ts.Username, ts.Password
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	disconnected := make(chan error, 1)
	if transport != relay.TransportUDP {
		opts.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &observedConn{c, disconnected}, nil
		}
	}
	old, err := relay.Allocate(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if ts.Allocations() != 1 {
		t.Fatalf("allocations before restart %d", ts.Allocations())
	}

	ts.Restart(t)
	if transport != relay.TransportUDP {
		select {
		case <-disconnected:
		case <-time.After(2 * time.Second):
			t.Fatal("restart left accepted connection open")
		}
	}

	if ts.Addr() != addr {
		t.Fatalf("addr changed: got %s, want %s", ts.Addr(), addr)
	}

	if ts.Allocations() != 0 {
		t.Fatalf("allocations after restart %d", ts.Allocations())
	}
	opts.DialContext = nil
	checkServerEcho(t, ts, opts)
}

type observedConn struct {
	net.Conn
	disconnected chan error
}

func (c *observedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err != nil {
		select {
		case c.disconnected <- err:
		default:
		}
	}
	return n, err
}

// opaqueConn hides the concrete *net.UDPConn so Allocate has to take the
// generic connected-conn path rather than the *net.UDPConn fast path.
type opaqueConn struct{ net.Conn }

// TestAllocateWithDialContext: a custom DialContext is used for the socket
// to the relay, receives the resolved relay address, and the allocation
// works over what it returns, whether that is a *net.UDPConn or any other
// connected datagram conn.
func TestAllocateWithDialContext(t *testing.T) {
	for _, tc := range []struct {
		name string
		wrap func(net.Conn) net.Conn
	}{
		{"udpconn", func(c net.Conn) net.Conn { return c }},
		{"opaque conn", func(c net.Conn) net.Conn { return &opaqueConn{c} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := turntest.Start(t)
			peer, _ := net.ListenPacket("udp4", "127.0.0.1:0")
			defer peer.Close()
			go func() {
				buf := make([]byte, 1500)
				for {
					n, from, err := peer.ReadFrom(buf)
					if err != nil {
						return
					}
					_, _ = peer.WriteTo(buf[:n], from)
				}
			}()

			var mu sync.Mutex
			var dialed []string
			dial := func(ctx context.Context, network, address string) (net.Conn, error) {
				mu.Lock()
				dialed = append(dialed, network+" "+address)
				mu.Unlock()
				var d net.Dialer
				c, err := d.DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return tc.wrap(c), nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a, err := relay.Allocate(ctx, relay.Options{Server: ts.Addr(), Username: ts.Username, Password: ts.Password, UDP: true, DialContext: dial})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			mu.Lock()
			got := append([]string(nil), dialed...)
			mu.Unlock()
			if len(got) != 1 || got[0] != "udp "+ts.Addr() {
				t.Fatalf("DialContext calls = %v, want exactly [udp %s]", got, ts.Addr())
			}
			rc := a.Relayed()
			if _, err := rc.WriteTo([]byte("ping"), peer.LocalAddr()); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 1500)
			_ = rc.SetReadDeadline(time.Now().Add(3 * time.Second))
			n, _, err := rc.ReadFrom(buf)
			if err != nil || string(buf[:n]) != "ping" {
				t.Fatalf("echo through custom dialer: n=%d err=%v", n, err)
			}
		})
	}
}

// TestAllocateDialContextError: a failing DialContext surfaces as the
// Allocate error and nothing else is dialed.
func TestAllocateDialContextError(t *testing.T) {
	boom := errors.New("no route via detour")
	_, err := relay.Allocate(context.Background(), relay.Options{Server: "127.0.0.1:3478", Username: "u", Password: "p", UDP: true,
		DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, boom }})
	if !errors.Is(err, boom) {
		t.Fatalf("got %v, want wrapped %v", err, boom)
	}
}

func TestTLSWithDialContext(t *testing.T) {
	ts, roots := turntest.StartTLS(t)
	calls := 0
	checkServerEcho(t, ts, relay.Options{
		UDP: true, Transport: relay.TransportTLS,
		TLS: &relay.TLSOptions{ServerName: "example.com", RootCAs: roots},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			calls++
			if network != "tcp" || address != ts.Addr() {
				t.Fatalf("dial %s %s, expected tcp %s", network, address, ts.Addr())
			}
			return new(net.Dialer).DialContext(ctx, network, address)
		},
	})
	if calls != 1 {
		t.Fatalf("dial calls = %d", calls)
	}
}

func TestTLSVerification(t *testing.T) {
	ts, roots := turntest.StartTLS(t)
	_, port, err := net.SplitHostPort(ts.Addr())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, server string
		opts         *relay.TLSOptions
		wantName     string
	}{
		{"untrusted", ts.Addr(), &relay.TLSOptions{RootCAs: x509.NewCertPool()}, ""},
		{"wrong name", ts.Addr(), &relay.TLSOptions{RootCAs: roots, ServerName: "wrong.invalid"}, "wrong.invalid"},
		{"original hostname", "localhost:" + port, &relay.TLSOptions{RootCAs: roots}, "localhost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			var socket net.Conn
			calls := 0
			a, err := relay.Allocate(ctx, relay.Options{
				Server: tc.server, Username: ts.Username, Password: ts.Password,
				Transport: relay.TransportTLS, TLS: tc.opts,
				DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
					calls++
					if network != "tcp" || address != ts.Addr() {
						t.Fatalf("unexpected dial %s %s", network, address)
					}
					c, err := new(net.Dialer).DialContext(ctx, network, address)
					socket = c
					return c, err
				},
			})
			if a != nil {
				a.Close()
				t.Fatal("accepted invalid certificate")
			}
			var nameErr x509.HostnameError
			var caErr x509.UnknownAuthorityError
			if tc.wantName != "" {
				if !errors.As(err, &nameErr) || nameErr.Host != tc.wantName {
					t.Fatalf("expected verification against %q, got %v", tc.wantName, err)
				}
			} else if !errors.As(err, &caErr) {
				t.Fatalf("expected unknown authority, got %v", err)
			}
			if calls != 1 || ts.Allocations() != 0 {
				t.Fatalf("dials=%d allocations=%d", calls, ts.Allocations())
			}
			if err := socket.SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("socket left open after failed handshake: %v", err)
			}
		})
	}
}

func TestInvalidTransport(t *testing.T) {
	for _, o := range []relay.Options{
		{Transport: "invalid"},
		{TLS: &relay.TLSOptions{}},
		{Transport: relay.TransportUDP, TLS: &relay.TLSOptions{}},
		{Transport: relay.TransportTCP, TLS: &relay.TLSOptions{}},
	} {
		o.Server = "127.0.0.1:3478"
		o.DialContext = func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dial with invalid transport")
			return nil, nil
		}
		if _, err := relay.Allocate(t.Context(), o); err == nil {
			t.Fatal("accepted invalid transport")
		}
	}
}

func TestCancelStreamSetup(t *testing.T) {
	for _, transport := range []relay.Transport{relay.TransportTLS, relay.TransportTCP} {
		t.Run(string(transport), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client, server := net.Pipe()
			defer server.Close()
			defer client.Close()
			result := make(chan error, 1)
			go func() {
				_, err := relay.Allocate(ctx, relay.Options{
					Server: "127.0.0.1:3478", Transport: transport,
					DialContext: func(context.Context, string, string) (net.Conn, error) { return client, nil },
				})
				result <- err
			}()
			// Leave the first TLS or STUN write partially blocked.
			_ = server.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := server.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected cancellation, got %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("setup failed to stop")
			}
			if err := client.SetDeadline(time.Now()); err == nil {
				t.Fatal("socket left open after cancellation")
			}
		})
	}
}

// blockedStream passes setup through, then stalls every write until the
// transport itself is closed, including the final TURN Refresh.
type blockedStream struct {
	net.Conn
	stall   chan struct{}
	started chan struct{}
	done    chan struct{}
	once    sync.Once
}

func (c *blockedStream) Write(p []byte) (int, error) {
	select {
	case <-c.stall:
		select {
		case c.started <- struct{}{}:
		default:
		}
		<-c.done
		return 0, net.ErrClosed
	default:
		return c.Conn.Write(p)
	}
}

func (c *blockedStream) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

func TestCloseWithBlockedStreamWrite(t *testing.T) {
	for _, transport := range []relay.Transport{relay.TransportTCP, relay.TransportTLS} {
		t.Run(string(transport), func(t *testing.T) {
			o := relay.Options{Transport: transport}
			var ts *turntest.Server
			if transport == relay.TransportTLS {
				var roots *x509.CertPool
				ts, roots = turntest.StartTLS(t)
				o.TLS = &relay.TLSOptions{RootCAs: roots}
			} else {
				ts = turntest.StartTCP(t)
			}
			o.Server, o.Username, o.Password = ts.Addr(), ts.Username, ts.Password
			c := &blockedStream{stall: make(chan struct{}), started: make(chan struct{}, 1), done: make(chan struct{})}
			o.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				raw, err := new(net.Dialer).DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				c.Conn = raw
				return c, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			a, err := relay.Allocate(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			close(c.stall)
			written := make(chan error, 1)
			go func() {
				_, err := a.Relayed().WriteTo([]byte("probe"), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345})
				written <- err
			}()
			select {
			case <-c.started:
			case <-time.After(time.Second):
				t.Fatal("write did not start")
			}
			closed := make(chan struct{})
			go func() {
				if transport == relay.TransportTLS {
					_ = a.Relayed().Close()
				}
				_ = a.Close()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("close blocked")
			}
			select {
			case err := <-written:
				if err == nil {
					t.Fatal("blocked write succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("write still blocked after close")
			}
		})
	}
}

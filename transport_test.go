package turnrelay_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pion/stun/v4"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

func TestTransportPolicy(t *testing.T) {
	base := tr.Config{Server: netip.MustParseAddrPort("192.0.2.1:2345"), TURNServer: "turn.example:3478", TURNUsername: "a", TURNPassword: "b"}
	endpoint := tr.TURNEndpoint{Server: "turn2.example:5349", Username: "c", Password: "d", Transport: tr.TransportTLS}
	for name, mutate := range map[string]func(*tr.Config){
		"invalid":           func(c *tr.Config) { c.TURNTransport = "quic" },
		"ambiguous":         func(c *tr.Config) { c.TURNUDP = new(bool); c.TURNTransport = tr.TransportTCP },
		"negative":          func(c *tr.Config) { c.TURNConnectTimeout = -1 },
		"plaintext options": func(c *tr.Config) { c.TURNTLS = &tr.TLSOptions{} },
		"downgrade":         func(c *tr.Config) { c.TURNTransport = tr.TransportTLS; c.TURNFallbacks[0].Transport = tr.TransportUDP },
		"wraparound":        func(c *tr.Config) {},
		"implicit fallback": func(c *tr.Config) { c.TURNFallbacks[0].Transport = ""; c.AllowInsecureFallback = true },
		"missing password":  func(c *tr.Config) { c.TURNTransport = tr.TransportTLS; c.TURNFallbacks[0].Password = "" },
		"invalid port":      func(c *tr.Config) { c.TURNTransport = tr.TransportTLS; c.TURNFallbacks[0].Server = "relay:0" },
	} {
		c := base
		c.TURNFallbacks = []tr.TURNEndpoint{endpoint}
		mutate(&c)
		if _, err := tr.New(c); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	if err := json.Unmarshal([]byte(`{"transport":"tls","fallbacks":[{"server":"relay:5349","username":"c","password":"d","transport":"tls"}]}`), &base); err != nil {
		t.Fatal(err)
	}
	if base.TURNTransport != tr.TransportTLS || len(base.TURNFallbacks) != 1 {
		t.Fatal("transport settings not decoded")
	}
	if _, err := tr.New(base); err != nil {
		t.Fatal(err)
	}
}

func startTransport(t *testing.T, cfg tr.Config) (*tr.Dialer, net.Conn) {
	t.Helper()
	d, err := tr.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if err = d.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	conn, err := d.DialContext(t.Context(), "udp", cfg.Server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return d, conn
}

func checkEcho(t *testing.T, d *tr.Dialer, c net.Conn, attempt int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	for d.Stats().Restarts < attempt {
		select {
		case <-ctx.Done():
			t.Fatalf("missing restart: %+v", d.Stats())
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatalf("ready: %v %+v", err, d.Stats())
	}
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	payload := []byte{7, byte(attempt), 9}
	if _, err := c.Write(payload); err != nil {
		t.Fatal(err)
	}
	var buf [32]byte
	n, err := c.Read(buf[:])
	if err != nil || !slices.Equal(buf[:n], payload) {
		t.Fatalf("echo on route %d: %q, %v", attempt, buf[:n], err)
	}
}

func TestTransportHandover(t *testing.T) {
	udp, tcp := turntest.Start(t), turntest.StartTCP(t)
	tls, roots := turntest.StartTLS(t)
	var mu sync.Mutex
	var got []string
	hellos := make(chan [16]byte, 4)
	vps := echoVPSWithHello(t, func(session [16]byte) {
		select {
		case hellos <- session:
		case <-t.Context().Done():
		}
	})
	cfg := tr.Config{
		Server: vps.Addr().AddrPort(), TURNServer: udp.Addr(), TURNUsername: udp.Username, TURNPassword: udp.Password,
		AllowInsecureFallback: true,
		TURNFallbacks: []tr.TURNEndpoint{
			{Server: tcp.Addr(), Username: tcp.Username, Password: tcp.Password, Transport: tr.TransportTCP},
			{Server: tls.Addr(), Username: tls.Username, Password: tls.Password, Transport: tr.TransportTLS, TLS: &tr.TLSOptions{RootCAs: roots}},
		},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			got = append(got, network+" "+addr)
			mu.Unlock()
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
	}
	d, c := startTransport(t, cfg)
	cfg.TURNFallbacks[1].TLS.ServerName = "wrong.invalid"
	cfg.TURNFallbacks[1].TLS.RootCAs = x509.NewCertPool()
	cfg.TURNFallbacks[0].Password = "changed"
	var initial [16]byte
	for i := range 4 {
		if i > 0 {
			d.Handover("test route rotation")
		}
		checkEcho(t, d, c, i)
		select {
		case id := <-hellos:
			if i == 0 {
				initial = id
			} else if id != initial {
				t.Fatalf("session changed on route %d", i)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing hello on route %d", i)
		}
	}
	want := []string{"udp " + udp.Addr(), "tcp " + tcp.Addr(), "tcp " + tls.Addr(), "udp " + udp.Addr()}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) || d.Stats().CredSlots != 3 {
		t.Fatalf("dials %v, stats %+v", got, d.Stats())
	}
}

func TestTransportFallback(t *testing.T) {
	for _, mode := range []string{"deadline", "identity", "credentials"} {
		t.Run(mode, func(t *testing.T) {
			primary, roots := turntest.StartTLS(t)
			other, ca := turntest.StartTLS(t)
			cfg := tr.Config{
				Server: echoVPS(t).Addr().AddrPort(), TURNTransport: tr.TransportTLS, TURNTLS: &tr.TLSOptions{RootCAs: roots},
				TURNConnectTimeout: time.Second,
				Fetcher: func(ctx context.Context, id string) (provider.Credential, error) {
					if mode == "deadline" {
						<-ctx.Done()
						return provider.Credential{}, ctx.Err()
					}
					pass := primary.Password
					if mode == "credentials" {
						pass = "bad-credential"
					}
					return provider.Credential{Relays: []string{primary.Addr()}, Username: primary.Username, Password: pass}, nil
				},
				TURNFallbacks: []tr.TURNEndpoint{{Server: other.Addr(), Username: other.Username, Password: other.Password, Transport: tr.TransportTLS, TLS: &tr.TLSOptions{RootCAs: ca}}},
			}
			if mode == "identity" {
				cfg.TURNTLS.ServerName = "wrong.invalid"
			}
			d, c := startTransport(t, cfg)
			checkEcho(t, d, c, 1)
			if other.Allocations() != 1 || primary.Allocations() != 0 || d.Stats().Restarts != 1 {
				t.Fatalf("incorrect fallback: %+v", d.Stats())
			}
		})
	}
}

func TestTransportCancelDuringSetup(t *testing.T) {
	entered := make(chan string, 2)
	cfg := tr.Config{Server: netip.MustParseAddrPort("192.0.2.1:2345"), TURNServer: "127.0.0.1:3478", TURNUsername: "a", TURNPassword: "b", TURNUDP: new(bool),
		TURNFallbacks: []tr.TURNEndpoint{{Server: "127.0.0.1:3479", Username: "c", Password: "d", Transport: tr.TransportUDP}},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			entered <- network
			<-ctx.Done()
			return nil, ctx.Err()
		}}
	d, c := startTransport(t, cfg)
	select {
	case n := <-entered:
		if n != "tcp" {
			t.Fatal(n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing dial")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("x")); !errors.Is(err, net.ErrClosed) || len(entered) != 0 {
		t.Fatalf("worker after close: %v %+v", err, d.Stats())
	}
}

// blockedPermissionConn lets allocation finish, then blocks the first
// exit-handshake write and the final Refresh until the TURN socket closes.
type blockedPermissionConn struct {
	net.Conn
	entered chan *blockedPermissionConn
	closed  chan struct{}
	once    sync.Once
}

func (c *blockedPermissionConn) Write(b []byte) (int, error) {
	var msg stun.Message
	if stun.IsMessage(b) && stun.Decode(b, &msg) == nil {
		switch msg.Type.Method {
		case stun.MethodCreatePermission:
			select {
			case c.entered <- c:
			default:
			}
			fallthrough
		case stun.MethodRefresh:
			<-c.closed
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(b)
}

func (c *blockedPermissionConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestTransportFallbackBlockedPermission(t *testing.T) {
	for _, transport := range []tr.TURNTransport{tr.TransportUDP, tr.TransportTCP} {
		t.Run(string(transport), func(t *testing.T) { checkBlockedPermission(t, transport, false) })
	}
	t.Run("cancel-udp", func(t *testing.T) { checkBlockedPermission(t, tr.TransportUDP, true) })
}

func checkBlockedPermission(t *testing.T, transport tr.TURNTransport, cancelDuringHandshake bool) {
	start := turntest.Start
	if transport == tr.TransportTCP {
		start = turntest.StartTCP
	}
	primary := start(t)
	other, ca := turntest.StartTLS(t)
	entered := make(chan *blockedPermissionConn, 1)
	cfg := tr.Config{
		Server: echoVPS(t).Addr().AddrPort(), TURNTransport: transport,
		TURNServer: primary.Addr(), TURNUsername: primary.Username, TURNPassword: primary.Password,
		TURNConnectTimeout: 500 * time.Millisecond, AllowInsecureFallback: true,
		TURNFallbacks: []tr.TURNEndpoint{{Server: other.Addr(), Username: other.Username, Password: other.Password, Transport: tr.TransportTLS, TLS: &tr.TLSOptions{RootCAs: ca}}},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := new(net.Dialer).DialContext(ctx, network, addr)
			if err != nil || addr != primary.Addr() {
				return c, err
			}
			return &blockedPermissionConn{Conn: c, entered: entered, closed: make(chan struct{})}, nil
		},
	}
	if cancelDuringHandshake {
		cfg.TURNConnectTimeout = time.Minute
	}
	d, c := startTransport(t, cfg)
	select {
	case blocked := <-entered:
		defer blocked.Close() // let cleanup finish even if the worker gets stuck
	case <-time.After(2 * time.Second):
		t.Fatal("primary never attempted CreatePermission")
	}
	if cancelDuringHandshake {
		closed := make(chan error, 1)
		go func() { closed <- d.Close() }()
		select {
		case err := <-closed:
			if err != nil || d.Stats().Connecting != 0 || d.Stats().Restarts != 0 || other.Allocations() != 0 {
				t.Fatalf("close during handshake: %v %+v", err, d.Stats())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("blocked handshake prevented dialer close")
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatalf("blocked handshake prevented fallback: %v %+v", err, d.Stats())
	}
	checkEcho(t, d, c, 1)
	// A timer left attached to the successful handshake would retire it.
	time.Sleep(cfg.TURNConnectTimeout + 100*time.Millisecond)
	checkEcho(t, d, c, 1)
	if other.Allocations() != 1 || d.Stats().Restarts != 1 {
		t.Fatalf("expected one successful fallback: %+v", d.Stats())
	}
}

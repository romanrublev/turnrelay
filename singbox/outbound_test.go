package singbox_test

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/exit"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/relay/turntest"
	turnrelaybox "github.com/romanrublev/turnrelay/singbox"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// echoVPS accepts obfs conns and echoes payload, dropping hellos, like the
// core dialer_test.go helper.
func echoVPS(t *testing.T) *obfstest.Server {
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
				buf := make([]byte, 2048)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					if _, ok := mux.ParseHello(buf[:n]); ok {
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

// Use the same lifecycle assertion and child scope as sing-box's outbound
// manager. Calling a locally declared Start method would mask API drift.
func startOutbound(t *testing.T, ob adapter.Outbound) *adapter.Scope {
	t.Helper()
	lifecycle, ok := ob.(adapter.Lifecycle)
	if !ok {
		t.Fatal("sing-box would skip this outbound during startup")
	}
	scope := adapter.NewScope(t.Context(), log.NewNOPFactory().Logger())
	t.Cleanup(func() {
		if err := scope.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, stage := range adapter.ListStartStages {
		if err := scope.Start(ob.Tag(), lifecycle, stage); err != nil {
			t.Fatal(err)
		}
	}
	return scope
}

func TestRegisterAndDialThroughOutbound(t *testing.T) {
	for _, mode := range []string{"static", "host"} {
		t.Run(mode, func(t *testing.T) { checkRegisteredOutbound(t, mode) })
	}
}

func checkRegisteredOutbound(t *testing.T, mode string) {
	ts := turntest.Start(t)
	vps := echoVPS(t)
	serverAP := netip.MustParseAddrPort(vps.Addr().String())

	registry := outbound.NewRegistry()
	options := turnrelaybox.TurnrelayOutboundOptions{
		ServerOptions: option.ServerOptions{Server: serverAP.Addr().String(), ServerPort: serverAP.Port()},
		Provider:      mode,
		TURNServer:    ts.Addr(),
		TURNUsername:  ts.Username,
		TURNPassword:  ts.Password,
		Connections:   3,
		Mode:          "srtp",
	}
	if mode == "host" {
		options.TURNServer, options.TURNUsername, options.TURNPassword = "", "", ""
		turnrelaybox.RegisterOutboundWithFetcher(registry, func(ctx context.Context, id string) (provider.Credential, error) {
			if id != "relay" {
				return provider.Credential{}, errors.New("unexpected source")
			}
			return provider.Credential{Username: ts.Username, Password: ts.Password, Relays: []string{ts.Addr()}}, nil
		})
	} else {
		turnrelaybox.RegisterOutbound(registry)
	}
	ctx := context.Background()
	ob, err := registry.CreateOutbound(ctx, nil, log.NewNOPFactory().Logger(), "relay", turnrelaybox.TypeTurnrelay, &options)
	if err != nil {
		t.Fatal(err)
	}
	if ob.Type() != turnrelaybox.TypeTurnrelay {
		t.Fatalf("type %q", ob.Type())
	}
	if got := ob.Network(); len(got) != 1 || got[0] != N.NetworkUDP {
		t.Fatalf("network %v", got)
	}

	scope := startOutbound(t, ob)

	// Datagram round trip through the outbound.
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c, err := ob.DialContext(dialCtx, "udp", M.SocksaddrFromNetIP(serverAP))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	deadline := time.Now().Add(10 * time.Second)
	var ok bool
	for time.Now().Before(deadline) && !ok {
		msg := []byte("ping")
		if _, err := c.Write(msg); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		buf := make([]byte, 64)
		n, err := c.Read(buf)
		if err == nil && string(buf[:n]) == "ping" {
			ok = true
		}
	}
	if !ok {
		t.Fatal("no echo through the outbound within the deadline")
	}

	// TCP is refused.
	if _, err := ob.DialContext(dialCtx, "tcp", M.ParseSocksaddr("1.1.1.1:443")); err == nil {
		t.Fatal("tcp should be refused")
	}
	if err := scope.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("after stop")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("write after scope closed: %v, want net.ErrClosed", err)
	}
}

func tcpEcho(t *testing.T) net.Addr {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr()
}

func TestExitModeThroughRegistry(t *testing.T) {
	ts := turntest.Start(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cert, err := obfs.GenerateServerCert()
	if err != nil {
		t.Fatal(err)
	}
	inst, err := exit.Listen(ctx, exit.ListenConfig{
		Address: "127.0.0.1:0", Cert: &cert, Mode: obfs.ModeSRTP, Password: "pw",
		Server: exit.ServerOptions{AllowPrivate: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer inst.Close()
	serverAP := netip.MustParseAddrPort(inst.Addr().String())

	registry := outbound.NewRegistry()
	turnrelaybox.RegisterOutbound(registry)
	options := turnrelaybox.TurnrelayOutboundOptions{
		ServerOptions: option.ServerOptions{Server: serverAP.Addr().String(), ServerPort: serverAP.Port()},
		ServerType:    "exit", Password: "pw", ServerFingerprint: hex.EncodeToString(obfs.CertFingerprint(cert)),
		Provider: "static", TURNServer: ts.Addr(), TURNUsername: ts.Username, TURNPassword: ts.Password,
		Connections: 3, Mode: "srtp",
	}
	ob, err := registry.CreateOutbound(ctx, nil, log.NewNOPFactory().Logger(), "relay", turnrelaybox.TypeTurnrelay, &options)
	if err != nil {
		t.Fatal(err)
	}
	if got := ob.Network(); len(got) != 2 {
		t.Fatalf("network %v, want tcp and udp", got)
	}
	scope := startOutbound(t, ob)
	echo := tcpEcho(t)
	dialCtx, cancel2 := context.WithTimeout(ctx, 20*time.Second)
	defer cancel2()
	c, err := ob.DialContext(dialCtx, "tcp", M.SocksaddrFromNet(echo))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("%q err %v", buf, err)
	}
	t.Run("connected UDP", func(t *testing.T) {
		for _, invalid := range []string{"example.org:53", "0.0.0.0:53", "127.0.0.1:0"} {
			if conn, err := ob.DialContext(dialCtx, "udp", M.ParseSocksaddr(invalid)); err == nil {
				conn.Close()
				t.Fatalf("accepted invalid UDP peer %s", invalid)
			}
		}
		peer, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close()
		dest := M.SocksaddrFromNet(peer.LocalAddr())
		udp, err := ob.DialContext(dialCtx, "udp", dest)
		if err != nil {
			t.Fatal(err)
		}
		defer udp.Close()
		if udp.RemoteAddr().String() != dest.String() {
			t.Fatalf("remote = %v, want %v", udp.RemoteAddr(), dest)
		}
		deadline := time.Now().Add(5 * time.Second)
		peer.SetDeadline(deadline)
		udp.SetDeadline(deadline)
		if _, err := udp.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 32)
		n, from, err := peer.ReadFrom(buf)
		if err != nil || string(buf[:n]) != "ping" {
			t.Fatalf("peer received %q: %v", buf[:n], err)
		}
		other, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		if _, err := other.WriteTo([]byte("other peer"), from); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.WriteTo([]byte("pong"), from); err != nil {
			t.Fatal(err)
		}
		n, err = udp.Read(buf)
		if err != nil || string(buf[:n]) != "pong" {
			t.Fatalf("client received %q: %v", buf[:n], err)
		}
	})
	if err := scope.Close(); err != nil {
		t.Fatal(err)
	}
	if pc, err := ob.ListenPacket(ctx, M.Socksaddr{}); err == nil {
		pc.Close()
		t.Fatal("exit accepted a new association after shutdown")
	}
}

func TestExitModeRequiresPassword(t *testing.T) {
	registry := outbound.NewRegistry()
	turnrelaybox.RegisterOutbound(registry)
	options := turnrelaybox.TurnrelayOutboundOptions{
		ServerOptions: option.ServerOptions{Server: "203.0.113.5", ServerPort: 56004},
		ServerType:    "exit", Provider: "static", TURNServer: "203.0.113.6:3478", TURNUsername: "u", TURNPassword: "p",
	}
	if _, err := registry.CreateOutbound(context.Background(), nil, log.NewNOPFactory().Logger(), "relay", turnrelaybox.TypeTurnrelay, &options); err == nil {
		t.Fatal("exit mode without a password accepted")
	}
	options.ServerType = "bogus"
	options.Password = "pw"
	if _, err := registry.CreateOutbound(context.Background(), nil, log.NewNOPFactory().Logger(), "relay", turnrelaybox.TypeTurnrelay, &options); err == nil {
		t.Fatal("unknown server_type accepted")
	}
}

func TestHostProviderRequiresExplicitRegistration(t *testing.T) {
	options := turnrelaybox.TurnrelayOutboundOptions{
		ServerOptions: option.ServerOptions{Server: "192.0.2.10", ServerPort: 56004},
		Provider:      "host",
	}
	registry := outbound.NewRegistry()
	turnrelaybox.RegisterOutbound(registry)
	if _, err := registry.CreateOutbound(t.Context(), nil, nil, "relay", turnrelaybox.TypeTurnrelay, &options); err == nil {
		t.Fatal("host credentials enabled by default")
	}
	registry = outbound.NewRegistry()
	turnrelaybox.RegisterOutboundWithFetcher(registry, func(context.Context, string) (provider.Credential, error) {
		t.Fatal("fetch during validation")
		return provider.Credential{}, nil
	})
	if _, err := registry.CreateOutbound(t.Context(), nil, nil, "", turnrelaybox.TypeTurnrelay, &options); err == nil {
		t.Fatal("missing source tag")
	}
	options.TURNPassword = "ambiguous"
	if _, err := registry.CreateOutbound(t.Context(), nil, nil, "relay", turnrelaybox.TypeTurnrelay, &options); err == nil {
		t.Fatal("accepted static and host credentials")
	}
}

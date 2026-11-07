package xray_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/xray"
	"github.com/xtls/xray-core/app/dispatcher"
	"github.com/xtls/xray-core/app/proxyman"
	_ "github.com/xtls/xray-core/app/proxyman/inbound"
	_ "github.com/xtls/xray-core/app/proxyman/outbound"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/features/routing"
)

func start(t *testing.T, peer net.Addr, open xray.OpenPacket) *core.Instance {
	t.Helper()
	h, err := xray.New("paired", peer, open)
	if err != nil {
		t.Fatal(err)
	}
	v, err := core.New(&core.Config{App: []*serial.TypedMessage{
		serial.ToTypedMessage(&dispatcher.Config{}),
		serial.ToTypedMessage(&proxyman.InboundConfig{}),
		serial.ToTypedMessage(&proxyman.OutboundConfig{}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.Close() })
	manager := v.GetFeature(outbound.ManagerType()).(outbound.Manager)
	if err := manager.AddHandler(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if err := v.Start(); err != nil {
		t.Fatal(err)
	}
	return v
}

func socket(t *testing.T) net.PacketConn {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	if err := pc.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return pc
}

func dial(t *testing.T, ctx context.Context, v *core.Instance, dest xnet.Destination) net.Conn {
	t.Helper()
	c, err := core.Dial(ctx, v, dest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func read(t *testing.T, c net.Conn, want string) {
	t.Helper()
	var b [2048]byte
	n, err := c.Read(b[:])
	if err != nil || string(b[:n]) != want {
		t.Fatalf("read %q, %v, want %q", b[:n], err, want)
	}
}

func TestIndependentFlows(t *testing.T) {
	peer := socket(t)
	stranger := socket(t)
	v := start(t, peer.LocalAddr(), func(context.Context) (net.PacketConn, error) {
		return net.ListenPacket("udp4", "127.0.0.1:0")
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dest := xnet.DestinationFromAddr(peer.LocalAddr())
	first, second := dial(t, ctx, v, dest), dial(t, ctx, v, dest)
	// Queue a burst on one flow, then reply to the two flows in reverse order.
	for _, msg := range []string{"a", "bb"} {
		if _, err := first.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(want string) net.Addr {
		var b [32]byte
		n, from, err := peer.ReadFrom(b[:])
		if err != nil || string(b[:n]) != want {
			t.Fatalf("received %q, %v, want %q", b[:n], err, want)
		}
		return from
	}
	one := receive("a")
	if receive("bb").String() != one.String() {
		t.Fatal("address changed within a flow")
	}
	if _, err := second.Write([]byte("ccc")); err != nil {
		t.Fatal(err)
	}
	two := receive("ccc")
	if one.String() == two.String() {
		t.Fatal("shared packet pipe")
	}
	if _, err := stranger.WriteTo([]byte("drop"), one); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.WriteTo([]byte("second"), two); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"first", "again"} {
		if _, err := peer.WriteTo([]byte(msg), one); err != nil {
			t.Fatal(err)
		}
	}
	read(t, first, "first")
	read(t, first, "again")
	read(t, second, "second")
}

type feedback chan error

func (f feedback) SubmitError(err error) { f <- err }

func TestRejectDestinations(t *testing.T) {
	peer := socket(t)
	var calls atomic.Int32
	v := start(t, peer.LocalAddr(), func(context.Context) (net.PacketConn, error) {
		calls.Add(1)
		return nil, errors.New("unexpected open")
	})
	dest := xnet.DestinationFromAddr(peer.LocalAddr())
	for _, invalid := range []xnet.Destination{
		xnet.TCPDestination(dest.Address, dest.Port),
		xnet.UDPDestination(xnet.DomainAddress("localhost"), dest.Port),
		xnet.UDPDestination(xnet.LocalHostIPv6, dest.Port),
		xnet.UDPDestination(dest.Address, dest.Port-1),
	} {
		f := make(feedback, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		c := dial(t, session.TrackedConnectionError(ctx, f), v, invalid)
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("rejected flow still readable")
		}
		select {
		case err := <-f:
			if !errors.Is(err, xray.ErrTarget) {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("missing destination error")
		}
		cancel()
	}
	if calls.Load() != 0 {
		t.Fatal("opened packet pipe for invalid destination")
	}
}

func TestPacketOverride(t *testing.T) {
	peer := socket(t)
	pc := socket(t)
	v := start(t, peer.LocalAddr(), func(context.Context) (net.PacketConn, error) { return pc, nil })
	d := v.GetFeature(routing.DispatcherType()).(routing.Dispatcher)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := make(feedback, 1)
	dest := xnet.DestinationFromAddr(peer.LocalAddr())
	link, err := d.Dispatch(session.TrackedConnectionError(ctx, f), dest)
	if err != nil {
		t.Fatal(err)
	}
	override := xnet.UDPDestination(dest.Address, dest.Port-1)
	packet := buf.FromBytes([]byte("invalid"))
	packet.UDP = &override
	if err := link.Writer.WriteMultiBuffer(buf.MultiBuffer{packet}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-f:
		if !errors.Is(err, xray.ErrTarget) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("missing per-packet error")
	}
	if err := peer.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, _, err := peer.ReadFrom(make([]byte, 10)); err == nil || n != 0 {
		t.Fatalf("forwarded invalid packet: n=%d err=%v", n, err)
	}
}

type observedConn struct {
	net.PacketConn
	deadline chan time.Time
	closed   chan struct{}
}

func (pc *observedConn) SetDeadline(t time.Time) error {
	pc.deadline <- t
	return pc.PacketConn.SetDeadline(t)
}

func (pc *observedConn) Close() error {
	defer close(pc.closed)
	return pc.PacketConn.Close()
}

func TestTeardown(t *testing.T) {
	for _, action := range []string{"cancel", "connection", "manager", "deadline"} {
		t.Run(action, func(t *testing.T) {
			peer := socket(t)
			pc := &observedConn{socket(t), make(chan time.Time, 1), make(chan struct{})}
			v := start(t, peer.LocalAddr(), func(context.Context) (net.PacketConn, error) { return pc, nil })
			deadline := time.Now().Add(10 * time.Second)
			if action == "deadline" {
				deadline = time.Now().Add(150 * time.Millisecond)
			}
			ctx, cancel := context.WithDeadline(t.Context(), deadline)
			defer cancel()
			c := dial(t, ctx, v, xnet.DestinationFromAddr(peer.LocalAddr()))
			select {
			case got := <-pc.deadline:
				if !got.Equal(deadline) {
					t.Fatalf("deadline %v, want %v", got, deadline)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no packet deadline")
			}
			switch action {
			case "cancel":
				cancel()
			case "connection":
				_ = c.Close()
			case "manager":
				if err := v.Close(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-pc.closed:
			case <-time.After(3 * time.Second):
				t.Fatal("packet pipe still open")
			}
			if _, err := c.Read(make([]byte, 1)); err == nil {
				t.Fatal("Xray connection still readable")
			}
		})
	}
}

func TestShutdownDuringOpen(t *testing.T) {
	peer := socket(t)
	started := make(chan struct{})
	stopped := make(chan struct{})
	v := start(t, peer.LocalAddr(), func(ctx context.Context) (net.PacketConn, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dial(t, ctx, v, xnet.DestinationFromAddr(peer.LocalAddr()))
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("factory never started")
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
		if ctx.Err() != nil {
			t.Fatal("shutdown waited for dial deadline")
		}
	default:
		t.Fatal("factory still running")
	}
}

func TestInvalidConfig(t *testing.T) {
	open := func(context.Context) (net.PacketConn, error) { return nil, errors.New("unexpected open") }
	for _, peer := range []net.Addr{
		nil, (*net.UDPAddr)(nil), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443},
		&net.UDPAddr{IP: net.IPv4zero, Port: 123},
		&net.UDPAddr{IP: net.IPv6loopback, Zone: "lo0", Port: 123},
		&net.UDPAddr{IP: net.IPv6loopback, Port: 0},
		&net.UDPAddr{IP: net.IPv6loopback, Port: 65536},
	} {
		if _, err := xray.New("invalid", peer, open); !errors.Is(err, xray.ErrTarget) {
			t.Fatalf("peer %v, got %v", peer, err)
		}
	}
	if _, err := xray.New("invalid", socket(t).LocalAddr(), nil); err == nil {
		t.Fatal("accepted nil factory")
	}
}

func TestOpenError(t *testing.T) {
	peer := socket(t)
	want := errors.New("open failed")
	v := start(t, peer.LocalAddr(), func(context.Context) (net.PacketConn, error) { return nil, want })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f := make(feedback, 1)
	c := dial(t, session.TrackedConnectionError(ctx, f), v, xnet.DestinationFromAddr(peer.LocalAddr()))
	select {
	case err := <-f:
		if !errors.Is(err, want) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("missing factory error")
	}
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("failed flow still readable")
	}
}

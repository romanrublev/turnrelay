package peer_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
	"github.com/xtls/xray-core/transport/internet/stat"
)

var (
	peer = &net.UDPAddr{IP: net.ParseIP("2001:db8::1"), Port: 1}
	exit = &net.UDPAddr{IP: net.ParseIP("2001:db8::2"), Port: 443}
)

type route struct {
	up, down chan []byte
	retired  chan struct{}
}

type mask struct {
	current atomic.Pointer[route]
	ctx     context.Context
	cancel  context.CancelFunc
}

func (m *mask) switchRoute() {
	next := &route{make(chan []byte, 32), make(chan []byte, 32), make(chan struct{})}
	if old := m.current.Swap(next); old != nil {
		close(old.retired) // Wake readers blocked on the old queues.
	}
}

// Supply both packet endpoints without opening any sockets.
func (*mask) HandleDial()   {}
func (*mask) HandleListen() {}

func (m *mask) WrapPacketConnClient(context.Context, net.PacketConn, *xnet.Destination, *internet.MaskDialer) (net.PacketConn, error) {
	return endpoint{m, peer, exit}, nil
}

func (m *mask) WrapPacketConnServer(context.Context, net.PacketConn) (net.PacketConn, error) {
	return endpoint{m, exit, peer}, nil
}

type endpoint struct {
	*mask
	local, remote *net.UDPAddr
}

func (e endpoint) LocalAddr() net.Addr            { return e.local }
func (e endpoint) Close() error                   { e.cancel(); return nil }
func (endpoint) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (endpoint) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (endpoint) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }

func (e endpoint) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		r := e.current.Load()
		in := r.down
		if e.local == exit {
			in = r.up
		}
		select {
		case <-e.ctx.Done():
			return 0, nil, net.ErrClosed
		case <-r.retired:
			continue
		case b := <-in:
			return copy(p, b), e.remote, nil
		}
	}
}

func (e endpoint) WriteTo(p []byte, addr net.Addr) (int, error) {
	// HandleDial supplies a placeholder on client writes. The listener
	// must reply to the logical peer returned by ReadFrom.
	r := e.current.Load()
	out := r.up
	if e.local == exit {
		a, ok := addr.(*net.UDPAddr)
		if !ok || a.AddrPort() != peer.AddrPort() {
			return 0, errors.New("unexpected reply address")
		}
		out = r.down
	}
	select {
	case <-e.ctx.Done():
		return 0, net.ErrClosed
	case <-r.retired: // Simulate loss in flight.
	case out <- bytes.Clone(p):
	}
	return len(p), nil
}

func TestStablePeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := &mask{ctx: ctx, cancel: cancel}
	m.switchRoute()
	settings := &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(),
		FinalMask:        internet.NewFinalMask(nil, []internet.UDPMask{m}, nil),
	}
	dest := xnet.DestinationFromAddr(exit)
	var accepts atomic.Int32
	first := make(chan net.Conn, 1)
	listener, err := kcp.NewListener(ctx, dest.Address, dest.Port, settings, func(_ context.Context, c stat.Connection) {
		if accepts.Add(1) == 1 {
			first <- c
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := kcp.DialKCP(ctx, dest, settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.(*kcp.Connection).SetState(kcp.StateTerminated)
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	send(t, client, "open")
	var server net.Conn
	select {
	case server = <-first:
	case <-ctx.Done():
		t.Fatal("accept:", ctx.Err())
	}
	defer server.(*kcp.Connection).SetState(kcp.StateTerminated)
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	check(t, server, "open")
	exchange := func(phase string) {
		t.Helper()
		send(t, client, phase+" request")
		check(t, server, phase+" request")
		send(t, server, phase+" reply")
		check(t, client, phase+" reply")
		if got, ok := server.RemoteAddr().(*net.UDPAddr); !ok || got.AddrPort() != peer.AddrPort() {
			t.Fatalf("%s switch: remote %v, want %v", phase, got, peer)
		}
		if n, active := accepts.Load(), listener.ActiveConnections(); n != 1 || active != 1 {
			t.Fatalf("%s switch: %d accepts, %d active", phase, n, active)
		}
	}
	exchange("before")
	m.switchRoute()
	exchange("after")
}

func send(t *testing.T, w io.Writer, msg string) {
	t.Helper()
	if n, err := io.WriteString(w, msg); err != nil || n != len(msg) {
		t.Fatalf("wrote %d bytes of %q: %v", n, msg, err)
	}
}

func check(t *testing.T, r io.Reader, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if n, err := io.ReadFull(r, got); err != nil || string(got) != want {
		t.Fatalf("read %q, want %q: %v", got[:n], want, err)
	}
}

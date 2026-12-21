package finalmask_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
)

// The fixture owns both endpoints. These hooks suppress the base UDP
// dial/listen, so there is no direct socket to fall back to.
type pairedMask struct {
	client *turnrelay.Dialer
	server *mux.Server
}

func (pairedMask) HandleDial()   {}
func (pairedMask) HandleListen() {}

func (m pairedMask) WrapPacketConnClient(ctx context.Context, base net.PacketConn, dest *xnet.Destination, _ *internet.MaskDialer) (net.PacketConn, error) {
	if base != nil || dest == nil || *dest != xnet.DestinationFromAddr(m.client.ServerAddr()) {
		return nil, turnrelay.ErrPeer
	}
	peer := m.client.ServerAddr()
	pc, err := m.client.ListenPacket(ctx, peer.AddrPort())
	if err != nil {
		return nil, err
	}
	return framed{clientPackets{pc, peer}}, nil
}

func (m pairedMask) WrapPacketConnServer(ctx context.Context, base net.PacketConn) (net.PacketConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if base != nil {
		return nil, errors.New("expected HandleListen to skip the base listener")
	}
	return framed{&serverPackets{PacketConn: m.server.PacketConn(), local: m.client.ServerAddr()}}, nil
}

type clientPackets struct {
	net.PacketConn
	peer *net.UDPAddr
}

func (c clientPackets) WriteTo(p []byte, addr net.Addr) (int, error) {
	// HandleDial makes Xray's PacketConnWrapper use 0.0.0.0:0.
	a, ok := addr.(*net.UDPAddr)
	if !ok || a == nil || a.Port != 0 || !a.IP.Equal(net.IPv4zero) || a.Zone != "" {
		return 0, turnrelay.ErrPeer
	}
	return c.PacketConn.WriteTo(p, c.peer)
}

type serverPackets struct {
	net.PacketConn
	local   *net.UDPAddr
	session atomic.Pointer[mux.SessionAddr]
}

func (s *serverPackets) LocalAddr() net.Addr { return s.local }

func (s *serverPackets) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := s.PacketConn.ReadFrom(p)
		if err != nil {
			return 0, nil, err
		}
		// kcp.Listener calls DestinationFromAddr, which panics on SessionAddr.
		// Bind one synthetic loopback address to the first authenticated identity.
		// A replacement allocation must keep that identity.
		id := addr.(mux.SessionAddr)
		if !s.session.CompareAndSwap(nil, &id) && *s.session.Load() != id {
			continue
		}
		return n, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}, nil
	}
}

func (s *serverPackets) WriteTo(p []byte, addr net.Addr) (int, error) {
	id := s.session.Load()
	a, ok := addr.(*net.UDPAddr)
	if id == nil || !ok || a == nil || a.Port != 1 || !a.IP.Equal(net.IPv4(127, 0, 0, 1)) || a.Zone != "" {
		return 0, turnrelay.ErrPeer
	}
	return s.PacketConn.WriteTo(p, *id)
}

// One data byte keeps arbitrary payloads out of the mux control namespace.
type framed struct{ net.PacketConn }

const maxPacket = turnrelay.MaxPayload - 1

func (c framed) WriteTo(p []byte, addr net.Addr) (int, error) {
	if len(p) == 0 || len(p) > maxPacket {
		return 0, mux.ErrDatagramSize
	}
	frame := make([]byte, len(p)+1)
	copy(frame[1:], p)
	if _, err := c.PacketConn.WriteTo(frame, addr); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c framed) ReadFrom(p []byte) (int, net.Addr, error) {
	var frame [turnrelay.MaxPayload + 1]byte
	for {
		n, addr, err := c.PacketConn.ReadFrom(frame[:])
		if err != nil {
			return 0, nil, err
		}
		if n > 1 && n <= turnrelay.MaxPayload && frame[0] == 0 {
			return copy(p, frame[1:n]), addr, nil
		}
	}
}

func TestFinalMaskDatagrams(t *testing.T) {
	f := loopback(t)
	server, err := f.mask.ListenUDP(f.ctx, f.dest.RawNetAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := f.mask.DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline, _ := f.ctx.Deadline()
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, maxPacket+1)
	var peer net.Addr
	for _, p := range [][]byte{
		{0}, mux.EncodeHello([16]byte{}), mux.EncodeProbe(1), mux.EncodeAuth(make([]byte, 16)),
		bytes.Repeat([]byte{0xff}, maxPacket),
	} {
		if n, err := client.Write(p); err != nil || n != len(p) {
			t.Fatalf("client write: %d bytes, %v", n, err)
		}
		var n int
		n, peer, err = server.ReadFrom(buf)
		if err != nil || !bytes.Equal(buf[:n], p) {
			t.Fatalf("server read: got %d bytes, want %d, error %v", n, len(p), err)
		}
		if n, err := server.WriteTo(p, peer); err != nil || n != len(p) {
			t.Fatalf("server write: %d bytes, %v", n, err)
		}
		clear(buf)
		if n, err := client.Read(buf); err != nil || !bytes.Equal(buf[:n], p) {
			t.Fatalf("client read: got %d bytes, want %d, error %v", n, len(p), err)
		}
	}
	if _, err := server.WriteTo([]byte{1}, f.dest.RawNetAddr()); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("server accepted unexpected peer: %v", err)
	}
	for _, p := range [][]byte{nil, buf} {
		if _, err := client.Write(p); !errors.Is(err, mux.ErrDatagramSize) {
			t.Fatalf("client write of %d bytes: %v", len(p), err)
		}
		if _, err := server.WriteTo(p, peer); !errors.Is(err, mux.ErrDatagramSize) {
			t.Fatalf("server write of %d bytes: %v", len(p), err)
		}
	}
}

// Feed an interloper between two packets from the same session. A read
// error here would stop Xray's kcp.Listener permanently.
type queuedSessions struct {
	net.PacketConn
	ids []mux.SessionAddr
}

func (q *queuedSessions) ReadFrom(p []byte) (int, net.Addr, error) {
	if len(q.ids) == 0 {
		return 0, nil, net.ErrClosed
	}
	id := q.ids[0]
	p[0] = byte(len(q.ids))
	q.ids = q.ids[1:]
	return 1, id, nil
}

func TestSessionIsolation(t *testing.T) {
	q := &queuedSessions{ids: []mux.SessionAddr{{1}, {2}, {1}}}
	server := &serverPackets{PacketConn: q}
	var buf [1]byte
	for _, want := range []byte{3, 1} {
		n, addr, err := server.ReadFrom(buf[:])
		if err != nil || n != 1 || buf[0] != want || addr.String() != "127.0.0.1:1" {
			t.Fatalf("want packet %d from paired session, got %v from %v, error %v", want, buf, addr, err)
		}
	}
}

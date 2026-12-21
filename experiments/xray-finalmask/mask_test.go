package finalmask_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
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
	pc, ok := m.server.PacketConn().(sessionPackets)
	if !ok {
		return nil, errors.New("mux packet connection lacks HasSession")
	}
	return framed{newServerPackets(pc, m.client.ServerAddr())}, nil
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

type sessionPackets interface {
	net.PacketConn
	HasSession(net.Addr) bool
}

// kcp.Listener needs UDP addresses even though the mux uses SessionAddr.
// Only metadata crosses this bridge. No socket binds to these addresses.
const maxPeers = 256

type serverPackets struct {
	sessionPackets
	local *net.UDPAddr

	mu     sync.Mutex
	byID   map[mux.SessionAddr]netip.AddrPort
	byPeer map[netip.AddrPort]mux.SessionAddr
	next   netip.AddrPort
}

func newServerPackets(pc sessionPackets, local *net.UDPAddr) *serverPackets {
	return &serverPackets{
		sessionPackets: pc, local: local,
		byID:   make(map[mux.SessionAddr]netip.AddrPort),
		byPeer: make(map[netip.AddrPort]mux.SessionAddr),
		next:   netip.MustParseAddrPort("127.0.0.1:1"),
	}
}

func (s *serverPackets) LocalAddr() net.Addr { return s.local }

// Called with mu held. HasSession includes the mux's grace period during
// handover. Never recycle an expired address: mKCP may still write to it.
func (s *serverPackets) live(id mux.SessionAddr) bool {
	if s.HasSession(id) {
		return true
	}
	delete(s.byPeer, s.byID[id])
	delete(s.byID, id)
	return false
}

func (s *serverPackets) peerFor(id mux.SessionAddr) (netip.AddrPort, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.live(id) {
		return netip.AddrPort{}, false
	}
	if peer, ok := s.byID[id]; ok {
		return peer, true
	}
	// Reap lazily on admission. Existing traffic only needs two lookups.
	for other := range s.byID {
		s.live(other)
	}
	peer := s.next
	if len(s.byID) >= maxPeers || !peer.Addr().IsLoopback() {
		return netip.AddrPort{}, false
	}
	s.byID[id], s.byPeer[peer] = peer, id
	if peer.Port() == 65535 {
		s.next = netip.AddrPortFrom(peer.Addr().Next(), 1)
	} else {
		s.next = netip.AddrPortFrom(peer.Addr(), peer.Port()+1)
	}
	return peer, true
}

func (s *serverPackets) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := s.sessionPackets.ReadFrom(p)
		if err != nil {
			return 0, nil, err
		}
		// Returning an admission error would stop kcp.Listener permanently.
		if id, ok := addr.(mux.SessionAddr); ok {
			if peer, ok := s.peerFor(id); ok {
				return n, net.UDPAddrFromAddrPort(peer), nil
			}
		}
	}
}

func (s *serverPackets) WriteTo(p []byte, addr net.Addr) (int, error) {
	a, ok := addr.(*net.UDPAddr)
	if !ok || a == nil || a.Port < 1 || a.Port > 65535 || a.Zone != "" {
		return 0, turnrelay.ErrPeer
	}
	peer := netip.AddrPortFrom(a.AddrPort().Addr().Unmap(), uint16(a.Port))
	s.mu.Lock()
	id, ok := s.byPeer[peer]
	ok = ok && s.live(id)
	s.mu.Unlock()
	if !ok {
		return 0, turnrelay.ErrPeer
	}
	return s.sessionPackets.WriteTo(p, id)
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

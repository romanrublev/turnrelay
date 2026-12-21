// Package finalmask experimentally connects Xray's UDP FinalMask to TurnRelay.
// Use only the UDP methods. Xray handles TCP separately.
package finalmask

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
)

// Client uses the configured peer of a started Dialer. Each independent
// mKCP client needs its own Dialer, which the caller must close.
func Client(d *turnrelay.Dialer) internet.FinalMask {
	return internet.NewFinalMask(nil, []internet.UDPMask{clientMask{dialer: d}}, nil)
}

// ClientWithRecovery adds end-to-end liveness probes to Client. Use with
// a matching NewServer and continuously reading mKCP endpoints only. Do not
// combine with DialWithRecovery. Canceling the dial context closes the view.
// The caller still owns the Dialer.
func ClientWithRecovery(d *turnrelay.Dialer) internet.FinalMask {
	return internet.NewFinalMask(nil, []internet.UDPMask{clientMask{dialer: d, recovery: true}}, nil)
}

// NewServer creates a mux server and its UDP mask for one mKCP listener.
// The local endpoint identifies the exit without binding a socket. Pass
// accepted allocations to the server's Handle method. Close the server if
// setup fails. Closing the listener also closes the mux server.
//
// The password must be nonempty. Queue depths may be 0 through 65536.
// ZombieAfter must be zero or at least 4 ns. Zero selects Core's defaults.
// On error the returned mask rejects both UDP operations.
func NewServer(opts mux.ServerOptions, local netip.AddrPort) (*mux.Server, internet.FinalMask, error) {
	const maxQueue = 1 << 16
	var s *mux.Server
	var err error
	switch {
	case !validEndpoint(local):
		err = errors.New("finalmask: invalid local endpoint")
	case opts.Password == "":
		err = errors.New("finalmask: missing mux password")
	case opts.UplinkQueue < 0 || opts.UplinkQueue > maxQueue || opts.DownlinkQueue < 0 || opts.DownlinkQueue > maxQueue:
		err = errors.New("finalmask: queue depths must be in [0,65536]")
	case opts.ZombieAfter != 0 && opts.ZombieAfter/4 <= 0:
		// Core starts a reaper with a ticker at one quarter of this interval.
		err = errors.New("finalmask: ZombieAfter must be zero or at least 4 ns")
	default:
		s = mux.NewServer(opts)
	}
	// A zero-value FinalMask would let Xray use its direct UDP transport.
	return s, internet.NewFinalMask(nil, []internet.UDPMask{serverMask{s, local}}, nil), err
}

func validEndpoint(ap netip.AddrPort) bool {
	ip := ap.Addr().Unmap().WithZone("")
	return ap.Port() != 0 && (ip.IsLoopback() || ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast())
}

type clientMask struct {
	dialer   *turnrelay.Dialer
	recovery bool
}
type serverMask struct {
	server *mux.Server
	local  netip.AddrPort
}

// Both roles must suppress both base UDP operations. Even a wrong-side
// call must fail before Xray can dial or listen directly.
func (clientMask) HandleDial()   {}
func (clientMask) HandleListen() {}
func (serverMask) HandleDial()   {}
func (serverMask) HandleListen() {}

func (clientMask) WrapPacketConnServer(context.Context, net.PacketConn) (net.PacketConn, error) {
	return nil, errors.New("finalmask: client cannot listen")
}

func (serverMask) WrapPacketConnClient(context.Context, net.PacketConn, *xnet.Destination, *internet.MaskDialer) (net.PacketConn, error) {
	return nil, errors.New("finalmask: server cannot dial")
}

func (m clientMask) WrapPacketConnClient(ctx context.Context, base net.PacketConn, dest *xnet.Destination, _ *internet.MaskDialer) (net.PacketConn, error) {
	if ctx == nil || base != nil || m.dialer == nil || dest == nil {
		return nil, turnrelay.ErrPeer
	}
	peer := m.dialer.ServerAddr()
	if !validEndpoint(peer.AddrPort()) || *dest != xnet.DestinationFromAddr(peer) {
		return nil, turnrelay.ErrPeer
	}
	pc, err := m.dialer.ListenPacket(ctx, peer.AddrPort())
	if err != nil {
		return nil, err
	}
	if m.recovery {
		path := watchPath(ctx, pc, peer, m.dialer)
		return framed{PacketConn: clientPackets{path, peer}, control: path.acceptReply}, nil
	}
	return framed{PacketConn: clientPackets{pc, peer}}, nil
}

func (m serverMask) WrapPacketConnServer(ctx context.Context, base net.PacketConn) (net.PacketConn, error) {
	if ctx == nil || m.server == nil || !validEndpoint(m.local) {
		return nil, errors.New("finalmask: expected context, mux server and local endpoint")
	}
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
	server := newServerPackets(pc, net.UDPAddrFromAddrPort(m.local))
	return framed{PacketConn: server, control: server.answerProbe}, nil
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

// MaxPeers bounds the number of sessions tracked by one listener.
const MaxPeers = 256

// Give each session a distinct documentation IP (RFC 3849) so RemoteAddr
// never suggests that the client connected from loopback.
var peerPrefix = netip.MustParsePrefix("2001:db8::/32")

// kcp.Listener needs UDP addresses even though the mux uses SessionAddr.
// Only metadata crosses this bridge. No socket binds to these addresses.
type serverPackets struct {
	sessionPackets
	local *net.UDPAddr

	mu     sync.Mutex
	byID   map[mux.SessionAddr]netip.AddrPort
	byPeer map[netip.AddrPort]mux.SessionAddr
	nextIP netip.Addr
}

func newServerPackets(pc sessionPackets, local *net.UDPAddr) *serverPackets {
	return &serverPackets{
		sessionPackets: pc, local: local,
		byID:   make(map[mux.SessionAddr]netip.AddrPort),
		byPeer: make(map[netip.AddrPort]mux.SessionAddr),
		nextIP: peerPrefix.Addr().Next(),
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
	if len(s.byID) >= MaxPeers || !peerPrefix.Contains(s.nextIP) {
		return netip.AddrPort{}, false
	}
	peer := netip.AddrPortFrom(s.nextIP, 1)
	s.byID[id], s.byPeer[peer] = peer, id
	s.nextIP = s.nextIP.Next()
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
	peer := a.AddrPort()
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
type framed struct {
	net.PacketConn
	control func([]byte, net.Addr)
}

// MaxPacket is the largest payload in bytes, including any mKCP headers.
const MaxPacket = turnrelay.MaxPayload - 1

func (c framed) WriteTo(p []byte, addr net.Addr) (int, error) {
	if len(p) == 0 || len(p) > MaxPacket {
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
		if c.control != nil {
			c.control(frame[:n], addr)
		}
	}
}

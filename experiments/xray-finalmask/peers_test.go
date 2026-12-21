package finalmask

import (
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
)

type queuedSessions struct {
	net.PacketConn
	queue   []net.Addr
	live    map[mux.SessionAddr]bool
	replies []net.Addr
}

func (q *queuedSessions) HasSession(addr net.Addr) bool {
	return q.live[addr.(mux.SessionAddr)]
}

func (q *queuedSessions) ReadFrom(p []byte) (int, net.Addr, error) {
	if len(q.queue) == 0 {
		return 0, nil, net.ErrClosed
	}
	addr := q.queue[0]
	q.queue = q.queue[1:]
	p[0] = byte(len(q.queue))
	return 1, addr, nil
}

func (q *queuedSessions) WriteTo(p []byte, addr net.Addr) (int, error) {
	q.replies = append(q.replies, addr)
	return len(p), nil
}

func logicalPeer(t *testing.T, addr net.Addr) *net.UDPAddr {
	t.Helper()
	peer, ok := addr.(*net.UDPAddr)
	if !ok || peer == nil || peer.Port != 1 || !netip.MustParsePrefix("2001:db8::/32").Contains(peer.AddrPort().Addr()) {
		t.Fatalf("want IPv6 documentation peer on port 1, got %v", addr)
	}
	return peer
}

func readPeer(t *testing.T, s *serverPackets, want byte) *net.UDPAddr {
	t.Helper()
	var buf [1]byte
	n, addr, err := s.ReadFrom(buf[:])
	if err != nil || n != 1 || buf[0] != want {
		t.Fatalf("want packet %d, got %v from %v, error %v", want, buf, addr, err)
	}
	return logicalPeer(t, addr)
}

func TestSessionIsolation(t *testing.T) {
	a, b := mux.SessionAddr{1}, mux.SessionAddr{2}
	q := &queuedSessions{
		queue: []net.Addr{a, nil, &net.UDPAddr{}, mux.SessionAddr{3}, b, a},
		live:  map[mux.SessionAddr]bool{a: true, b: true},
	}
	s := newServerPackets(q, nil)
	first, second := readPeer(t, s, 5), readPeer(t, s, 1)
	if first.AddrPort() != netip.MustParseAddrPort("[2001:db8::1]:1") {
		t.Fatalf("unexpected first peer %v", first)
	}
	if first.IP.Equal(second.IP) || readPeer(t, s, 0).AddrPort() != first.AddrPort() {
		t.Fatal("wanted distinct, stable UDP peers")
	}
	for _, addr := range []net.Addr{
		nil, (*net.UDPAddr)(nil), a, &net.TCPAddr{IP: first.IP, Port: first.Port},
		&net.UDPAddr{IP: first.IP, Port: first.Port + 65536},
		&net.UDPAddr{IP: first.IP, Port: first.Port - 65536},
		&net.UDPAddr{IP: first.IP, Port: first.Port, Zone: "zone"},
		&net.UDPAddr{IP: net.IPv4zero, Port: first.Port},
		&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: first.Port},
		&net.UDPAddr{IP: net.IPv6loopback, Port: first.Port},
		&net.UDPAddr{IP: first.IP, Port: 1234},
	} {
		if _, err := s.WriteTo([]byte{1}, addr); !errors.Is(err, turnrelay.ErrPeer) {
			t.Fatalf("invalid peer %v: %v", addr, err)
		}
	}
	for _, addr := range []net.Addr{second, first} {
		if _, err := s.WriteTo([]byte{1}, addr); err != nil {
			t.Fatal(err)
		}
	}
	if len(q.replies) != 2 || q.replies[0] != b || q.replies[1] != a {
		t.Fatalf("misrouted replies: %v", q.replies)
	}
}

func TestPeerCapacityAndExpiry(t *testing.T) {
	q := &queuedSessions{live: make(map[mux.SessionAddr]bool)}
	s := newServerPackets(q, nil)
	var first netip.AddrPort
	for i := range MaxPeers {
		id := mux.SessionAddr{byte(i), byte(i >> 8)}
		q.live[id] = true
		peer, ok := s.peerFor(id)
		if !ok {
			t.Fatalf("failed to admit client %d", i)
		}
		if i == 0 {
			first = peer
		}
	}
	a, b, extra := mux.SessionAddr{}, mux.SessionAddr{1}, mux.SessionAddr{0, 0, 1}
	q.live[extra] = true
	q.queue = []net.Addr{extra, a, extra}
	if got := readPeer(t, s, 1).AddrPort(); got != first {
		t.Fatalf("overflow displaced %v with %v", first, got)
	}
	delete(q.live, a)
	fresh := readPeer(t, s, 0)
	if fresh.AddrPort() == first || len(s.byPeer) != MaxPeers || len(s.byID) != MaxPeers {
		t.Fatal("new admission must reclaim space without reusing the expired address")
	}
	expired := net.UDPAddrFromAddrPort(s.byID[b])
	delete(q.live, b)
	for _, addr := range []net.Addr{net.UDPAddrFromAddrPort(first), expired} {
		if _, err := s.WriteTo([]byte{1}, addr); !errors.Is(err, turnrelay.ErrPeer) {
			t.Fatalf("expired peer %v: %v", addr, err)
		}
	}
	if _, err := s.WriteTo([]byte{1}, fresh); err != nil || len(q.replies) != 1 || q.replies[0] != extra {
		t.Fatalf("unexpected replies %v, error %v", q.replies, err)
	}
}

func TestPeerAddressExhaustion(t *testing.T) {
	a, b := mux.SessionAddr{1}, mux.SessionAddr{2}
	q := &queuedSessions{
		queue: []net.Addr{a, b, a},
		live:  map[mux.SessionAddr]bool{a: true, b: true},
	}
	s := newServerPackets(q, nil)
	last := netip.MustParseAddrPort("[2001:db8:ffff:ffff:ffff:ffff:ffff:ffff]:1")
	s.nextIP = last.Addr()
	for _, want := range []byte{2, 0} {
		if got := readPeer(t, s, want).AddrPort(); got != last {
			t.Fatalf("want last documentation peer %v, got %v", last, got)
		}
	}
	delete(q.live, a)
	if _, ok := s.peerFor(b); ok {
		t.Fatal("address exhaustion must persist after expiry")
	}
	if _, err := s.WriteTo([]byte{1}, net.UDPAddrFromAddrPort(last)); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("expired last peer: %v", err)
	}
}

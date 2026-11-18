package exit

import (
	"net"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

func sendGap(t *testing.T, pipe net.PacketConn, peer net.Addr, id uint16, dests []net.Addr) {
	t.Helper()
	for _, seq := range []uint32{0, 2} {
		for i, dest := range dests {
			f, err := EncodeUDPFrame(id, M.SocksaddrFromNet(dest), []byte{byte(i), byte(seq)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pipe.WriteTo(prependSeq(seq, f), peer); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func checkGap(t *testing.T, pc net.PacketConn, dests []net.Addr, raw bool) {
	t.Helper()
	pc.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 128)
	next := make([]byte, len(dests))
	for range len(dests) * 2 {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatalf("after %v: %v", next, err)
		}
		data := buf[:n]
		if raw {
			id, src, payload, err := decodeReply(data)
			if err != nil || id != 7 {
				t.Fatalf("id=%d err=%v", id, err)
			}
			data, from = payload, src.UDPAddr()
		}
		if len(data) != 2 || int(data[0]) >= len(dests) || from.String() != dests[data[0]].String() || next[data[0]] != data[1] {
			t.Fatalf("misrouted or out of order: %v from %v, want %v", data, from, next)
		}
		next[data[0]] += 2
	}
}

func TestClientReleasesSilentGaps(t *testing.T) {
	left, right := newLossyPair(0, 1)
	c := NewClient(left, right.self, ClientOptions{})
	defer c.Close()
	u := rawUDP(t, NewDemux(right))
	pc, err := c.ListenPacket(t.Context(), M.Socksaddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	dests := []net.Addr{udpEcho(t), udpEcho(t)}
	sendGap(t, u, left.self, pc.(*clientAssoc).id, dests)
	checkGap(t, pc, dests, false)
}

func TestServerReleasesSilentGaps(t *testing.T) {
	server := startServer(t, ServerOptions{AllowPrivate: true})
	_, d := rawClient(t, server)
	u := rawUDP(t, d)
	dests := []net.Addr{udpEcho(t), udpEcho(t)}
	sendGap(t, u, server, 7, dests)
	checkGap(t, u, dests, true)
}

func TestServerReleasesSilentGapsAcrossPeers(t *testing.T) {
	server := startServer(t, ServerOptions{AllowPrivate: true})
	dest := M.SocksaddrFromNet(udpEcho(t))
	var peers [2]net.PacketConn
	for i := range peers {
		_, d := rawClient(t, server)
		peers[i] = rawUDP(t, d)
	}
	for _, seq := range []uint32{0, 2} {
		for i, peer := range peers {
			frame, err := EncodeUDPFrame(7, dest, []byte{byte(i), byte(seq)})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := peer.WriteTo(prependSeq(seq, frame), server); err != nil {
				t.Fatal(err)
			}
		}
	}
	buf := make([]byte, 128)
	for i, peer := range peers {
		peer.SetReadDeadline(time.Now().Add(time.Second))
		for _, want := range []byte{0, 2} {
			n, _, err := peer.ReadFrom(buf)
			if err != nil {
				t.Fatalf("peer %d: %v", i, err)
			}
			id, src, payload, err := decodeReply(buf[:n])
			if err != nil || id != 7 || src.String() != dest.String() || len(payload) != 2 || payload[0] != byte(i) || payload[1] != want {
				t.Fatalf("peer %d expected seq %d, received id=%d src=%s payload=%v err=%v", i, want, id, src, payload, err)
			}
		}
	}
}

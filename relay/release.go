package relay

import (
	"net"
	"sync/atomic"

	"github.com/pion/stun/v4"
)

// Pion starts a retransmission timer for the final zero-lifetime Refresh,
// then returns from Close immediately. Keep its transaction alive until
// the matching response arrives or the existing socket shutdown timer fires.
// No STUN decoding on the data path before shutdown.
type releaseSocket struct {
	net.PacketConn
	closing atomic.Bool
	request atomic.Pointer[[stun.TransactionIDSize]byte]
	done    chan struct{}
}

func (s *releaseSocket) WriteTo(p []byte, addr net.Addr) (int, error) {
	if s.closing.Load() && s.request.Load() == nil && stun.IsMessage(p) {
		var msg stun.Message
		if stun.Decode(p, &msg) == nil && msg.Type == stun.NewType(stun.MethodRefresh, stun.ClassRequest) {
			if life, err := msg.Get(stun.AttrLifetime); err == nil && len(life) == 4 && [4]byte(life) == [4]byte{} {
				tx := msg.TransactionID
				s.request.Store(&tx)
			}
		}
	}
	return s.PacketConn.WriteTo(p, addr)
}

func (s *releaseSocket) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := s.PacketConn.ReadFrom(p)
	if tx := s.request.Load(); tx != nil && n > 0 && stun.IsMessage(p[:n]) {
		var msg stun.Message
		if stun.Decode(p[:n], &msg) == nil && msg.Type == stun.NewType(stun.MethodRefresh, stun.ClassSuccessResponse) && msg.TransactionID == *tx {
			select {
			case s.done <- struct{}{}:
			default:
			}
		}
	}
	return n, addr, err
}

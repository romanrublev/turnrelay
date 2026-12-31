package exit

import (
	"context"
	"errors"
	"net"
	"syscall"
)

func (s *Server) listenAssocUDP(ctx context.Context) (net.PacketConn, error) {
	bind := net.JoinHostPort(s.o.Bind, "0")
	if s.o.Bind != "" && !net.ParseIP(s.o.Bind).IsUnspecified() {
		return s.lc.ListenPacket(ctx, "udp", bind)
	}

	// Darwin can give a dual-stack :0 socket a port already held by a
	// specific IPv4 listener. Replies then go to that listener. Let the OS
	// choose a candidate, but bind it explicitly to check for conflicts
	// before sending any data. Keep one dual-stack socket per association.
	// Bound the work while assocFor holds the association table lock.
	var lastConflict error
	for range 4 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		candidate, err := s.lc.ListenPacket(ctx, "udp", bind)
		if err != nil {
			return nil, err
		}
		addr := candidate.LocalAddr().String()
		if err := candidate.Close(); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pc, err := s.lc.ListenPacket(ctx, "udp", addr)
		if !errors.Is(err, syscall.EADDRINUSE) {
			return pc, err
		}
		lastConflict = err
	}
	return nil, lastConflict
}

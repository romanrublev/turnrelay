//go:build !darwin

package exit

import (
	"context"
	"net"
)

func (s *Server) listenAssocUDP(ctx context.Context) (net.PacketConn, error) {
	return s.lc.ListenPacket(ctx, "udp", net.JoinHostPort(s.o.Bind, "0"))
}

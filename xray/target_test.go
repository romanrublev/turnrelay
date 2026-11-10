package xray

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
)

func TestRejectRewrittenDestination(t *testing.T) {
	peer := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
	h, err := New("test", peer, func(context.Context) (net.PacketConn, error) {
		t.Fatal("rewritten flow reached packet factory")
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	target := xnet.DestinationFromAddr(peer)
	ctx := session.ContextWithOutbounds(t.Context(), []*session.Outbound{{
		Target: target, OriginalTarget: xnet.UDPDestination(target.Address, target.Port+1),
	}})
	if err := h.run(ctx, nil, nil, new(sync.WaitGroup)); !errors.Is(err, ErrTarget) {
		t.Fatalf("expected ErrTarget, got %v", err)
	}
}

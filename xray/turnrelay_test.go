package xray_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs/obfstest"
	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
)

func TestTurnRelay(t *testing.T) {
	relay := turntest.Start(t)
	peer := obfstest.ListenSRTP(t)
	cfg := turnrelay.Config{
		TURNServer: relay.Addr(), TURNUsername: relay.Username, TURNPassword: relay.Password,
		Server: peer.Addr().AddrPort(), Password: "local-test", Connections: 1,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	server := mux.NewServer(mux.ServerOptions{Password: cfg.Password})
	defer server.Close()
	go func() {
		conn, err := peer.Accept(ctx)
		if err == nil {
			_ = server.Handle(ctx, conn)
		}
	}()

	v := start(t, peer.Addr(), func(ctx context.Context) (net.PacketConn, error) {
		return turnrelay.OpenPacket(ctx, cfg)
	})
	c := dial(t, ctx, v, xnet.DestinationFromAddr(peer.Addr()))
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"through TURN", "second packet"} {
		if _, err := c.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		var b [128]byte
		n, from, err := pipe.ReadFrom(b[:])
		if err != nil || string(b[:n]) != msg {
			t.Fatalf("paired node received %q, %v, want %q", b[:n], err, msg)
		}
		if _, err := pipe.WriteTo(b[:n], from); err != nil {
			t.Fatal(err)
		}
		read(t, c, msg)
	}
	if relay.Allocations() != 1 {
		t.Fatalf("expected one live TURN allocation, got %d", relay.Allocations())
	}
}

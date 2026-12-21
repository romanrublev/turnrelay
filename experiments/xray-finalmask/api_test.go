package finalmask_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/experiments/xray-finalmask"
	"github.com/romanrublev/turnrelay/mux"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
)

func TestMaskRoles(t *testing.T) {
	ctx := t.Context()
	s := mux.NewServer(mux.ServerOptions{Password: "loopback-only"})
	defer s.Close()
	local := netip.MustParseAddrPort("127.0.0.1:12345")
	dest := xnet.DestinationFromAddr(net.UDPAddrFromAddrPort(local))
	server := finalmask.Server(s, local)
	// The listener has no Dialer and reports the exit, ignoring the bind address.
	bind := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	for _, mask := range []internet.FinalMask{finalmask.Client(nil), finalmask.Client(&turnrelay.Dialer{}), server} {
		if conn, err := mask.DialUDP(ctx, dest); err == nil || conn != nil {
			t.Fatalf("unexpected dial: %v, %v", conn, err)
		}
	}
	for _, mask := range []internet.FinalMask{finalmask.Client(nil), finalmask.Server(nil, local), finalmask.Server(s, netip.AddrPort{})} {
		if pc, err := mask.ListenUDP(ctx, bind); err == nil || pc != nil {
			t.Fatalf("unexpected listener: %v, %v", pc, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if pc, err := server.ListenUDP(canceled, bind); !errors.Is(err, context.Canceled) || pc != nil {
		t.Fatalf("listen after cancellation: %v, %v", pc, err)
	}
	pc, err := server.ListenUDP(ctx, bind)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if pc.LocalAddr().String() != local.String() {
		t.Fatalf("listener reports %v, want %v", pc.LocalAddr(), local)
	}
}

func TestRejectInvalidEndpoints(t *testing.T) {
	s := mux.NewServer(mux.ServerOptions{Password: "loopback-only"})
	defer s.Close()
	for _, addr := range []string{"127.0.0.1:0", "0.0.0.0:123", "[::]:123", "[::ffff:0.0.0.0]:123", "224.0.0.1:123"} {
		local := netip.MustParseAddrPort(addr)
		if pc, err := finalmask.Server(s, local).ListenUDP(t.Context(), nil); err == nil || pc != nil {
			t.Fatalf("unexpected listener for %s", addr)
		}
		if conn, err := finalmask.DialWithRecovery(t.Context(), "udp", addr); err == nil || conn != nil {
			t.Fatalf("unexpected dial to %s", addr)
		}
	}
	for _, network := range []string{"", "tcp", "tcp4", "unix", "udp7"} {
		if conn, err := finalmask.DialWithRecovery(t.Context(), network, "127.0.0.1:12345"); !errors.Is(err, turnrelay.ErrTCPUnsupported) || conn != nil {
			t.Fatalf("network %q: %v, %v", network, conn, err)
		}
	}
}

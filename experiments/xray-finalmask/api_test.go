package finalmask_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/experiments/xray-finalmask"
	"github.com/romanrublev/turnrelay/mux"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
)

func TestMaskRoles(t *testing.T) {
	ctx := t.Context()
	local := netip.MustParseAddrPort("127.0.0.1:12345")
	dest := xnet.DestinationFromAddr(net.UDPAddrFromAddrPort(local))
	s, server, err := finalmask.NewServer(mux.ServerOptions{Password: "loopback-only"}, local)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The listener has no Dialer and reports the exit, ignoring the bind address.
	bind := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	for _, mask := range []internet.FinalMask{finalmask.Client(nil), finalmask.Client(&turnrelay.Dialer{}), server} {
		if conn, err := mask.DialUDP(ctx, dest); err == nil || conn != nil {
			t.Fatalf("unexpected dial: %v, %v", conn, err)
		}
	}
	if pc, err := finalmask.Client(nil).ListenUDP(ctx, bind); err == nil || pc != nil {
		t.Fatalf("unexpected client listener: %v, %v", pc, err)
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
	for _, addr := range []string{"127.0.0.1:0", "0.0.0.0:123", "[::]:123", "[::ffff:0.0.0.0]:123", "224.0.0.1:123"} {
		local := netip.MustParseAddrPort(addr)
		rejectServer(t, mux.ServerOptions{Password: "loopback-only"}, local)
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

func rejectServer(t *testing.T, opts mux.ServerOptions, local netip.AddrPort) {
	t.Helper()
	// A leaked mux reaper cannot outlive this synctest bubble.
	synctest.Test(t, func(t *testing.T) {
		s, mask, err := finalmask.NewServer(opts, local)
		if err == nil || s != nil || !mask.HasMasks() {
			t.Fatalf("expected a disabled mask and no server for %v at %v", opts, local)
		}
		if pc, err := mask.ListenUDP(t.Context(), nil); err == nil || pc != nil {
			t.Fatalf("unexpected listener: %v, %v", pc, err)
		}
	})
}

func TestServerOptions(t *testing.T) {
	local := netip.MustParseAddrPort("127.0.0.1:12345")
	const password = "loopback-only"
	rejectServer(t, mux.ServerOptions{Password: password}, netip.AddrPort{})
	for _, opts := range []mux.ServerOptions{
		{},
		{Password: password, UplinkQueue: -1},
		{Password: password, DownlinkQueue: -1},
		{Password: password, UplinkQueue: 65537},
		{Password: password, DownlinkQueue: 65537},
		{Password: password, ZombieAfter: -time.Second},
		{Password: password, ZombieAfter: time.Nanosecond},
		{Password: password, ZombieAfter: 3 * time.Nanosecond},
	} {
		rejectServer(t, opts, local)
	}
	s, _, err := finalmask.NewServer(mux.ServerOptions{
		Password: password, UplinkQueue: 65536, DownlinkQueue: 65536, ZombieAfter: 4 * time.Nanosecond,
	}, local)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

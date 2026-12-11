package turnrelay_test

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/static"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

// Compile as a host would. Additions to the Dialer need no test changes.
type session interface {
	Start(context.Context) error
	WaitReady(context.Context, int) error
	DialContext(context.Context, string, netip.AddrPort) (net.Conn, error)
	ListenPacket(context.Context, netip.AddrPort) (net.PacketConn, error)
	ServerAddr() *net.UDPAddr
	Stats() turnrelay.Stats
	Handover(string)
	Close() error
}

var (
	_ session                                                         = (*turnrelay.Dialer)(nil)
	_ func(turnrelay.Config) (*turnrelay.Dialer, error)               = turnrelay.New
	_ func(context.Context, turnrelay.Config) (net.PacketConn, error) = turnrelay.OpenPacket
	_ func(context.Context, string, string) (net.Conn, error)         = turnrelay.Config{}.DialContext
	_ func(string, string, string) provider.Fetcher                   = static.New
	_ func(context.Context, string) (provider.Credential, error)      = turnrelay.Config{}.Fetcher
	_ obfs.Mode                                                       = turnrelay.Config{}.Mode
)

func TestOpenPacketOwnsAllocation(t *testing.T) {
	ts := turntest.Start(t)
	vps := echoVPS(t)
	addr := vps.Addr()
	peer := (&net.UDPAddr{IP: addr.IP.To16(), Port: addr.Port}).AddrPort()
	staticFetch := static.New(ts.Addr(), ts.Username, ts.Password)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pc, err := turnrelay.OpenPacket(ctx, turnrelay.Config{
		Server: peer,
		Fetcher: func(ctx context.Context, id string) (provider.Credential, error) {
			if id != "default" {
				t.Errorf("unexpected source %q", id)
			}
			return staticFetch(ctx, id)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if n := ts.Allocations(); n != 1 {
		t.Fatalf("got %d TURN allocations, want 1", n)
	}
	if _, err := pc.WriteTo([]byte("ping"), net.UDPAddrFromAddrPort(peer)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	n, from, err := pc.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "ping" || from == nil || from.String() != addr.String() {
		t.Fatalf("echo %q from %v: %v", buf[:n], from, err)
	}
	if err := pc.Close(); err != nil {
		t.Fatal(err)
	}
	// The local TURN server processes the allocation deletion asynchronously.
	deadline := time.Now().Add(2 * time.Second)
	for ts.Allocations() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("allocation still active after packet socket close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("session context expired before close could be verified: %v", err)
	}
}

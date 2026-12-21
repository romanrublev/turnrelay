package finalmask_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/finalmask/turn"
	"github.com/xtls/xray-core/transport/internet/kcp"
	"github.com/xtls/xray-core/transport/internet/stat"
)

func trialFixture(t *testing.T, arm string) *fixture {
	switch arm {
	case "default", "explicit":
		return loopback(t)
	case "auto":
		return autoLoopback(t)
	case "direct", "standard":
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		t.Cleanup(cancel)
		ctx = session.ContextWithOutbounds(ctx, []*session.Outbound{{Gateway: xnet.LocalHostIP}})
		f := &fixture{ctx: ctx, dest: xnet.UDPDestination(xnet.LocalHostIP, 0)}
		if arm == "standard" {
			s := turntest.Start(t)
			f.turn = s
			cfg := &turn.Config{Servers: []*turn.Server{{Server: s.Addr(), Username: s.Username, Password: s.Password}}}
			f.mask = internet.NewFinalMask(nil, []internet.UDPMask{cfg}, nil)
			f.mask.OwnerCtx = ctx
		}
		return f
	default:
		t.Fatal("unknown arm", arm)
		return nil
	}
}

func TestTrial(t *testing.T) {
	out := os.NewFile(3, "trial")
	row := result{}
	t.Cleanup(func() {
		if err := json.NewEncoder(out).Encode(row); err != nil {
			t.Error(err)
		}
		out.Close()
	})
	arm := os.Getenv("COMPARISON_ARM")
	f := trialFixture(t, arm)
	settings := &internet.MemoryStreamConfig{ProtocolSettings: kcp.NewConfig(), FinalMask: f.mask}
	listen := *settings
	if arm == "standard" {
		// The PR's mask is client-only. The peer listens on ordinary UDP.
		listen.FinalMask = internet.FinalMask{}
	}
	accepted := make(chan net.Conn, 1)
	listener, err := kcp.NewListener(f.ctx, f.dest.Address, f.dest.Port, &listen, func(_ context.Context, conn stat.Connection) {
		select {
		case accepted <- conn:
		default:
			t.Error("unexpected mKCP connection")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := kcp.DialKCP(f.ctx, xnet.DestinationFromAddr(listener.Addr()), settings)
	if err != nil {
		t.Fatal(err)
	}
	defer client.(*kcp.Connection).SetState(kcp.StateTerminated)
	deadline, ok := f.ctx.Deadline()
	if !ok {
		t.Fatal("missing fixture deadline")
	}
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Write([]byte("open")); err != nil {
		t.Fatal(err)
	}
	var server net.Conn
	select {
	case server = <-accepted:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	defer server.(*kcp.Connection).SetState(kcp.StateTerminated)
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	checkBytes(t, server, []byte("open"))

	// Same deterministic payloads on every path. Keep each probe distinct
	// so stale bytes cannot satisfy the post-restart verification.
	var data [256 << 10]byte
	var recovery [64]byte
	rng := rand.NewChaCha8([32]byte{})
	rng.Read(data[:])
	rng.Read(recovery[:])
	rtt := func(p []byte) time.Duration {
		start := time.Now()
		if err := roundTrip(client, server, p); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	for i := range 20 {
		elapsed := rtt(data[i*64:][:64])
		if i >= 4 {
			row.RTT = append(row.RTT, float64(elapsed)/1e6)
		}
	}
	row.Mbps = 2 * 8 * float64(len(data)) / rtt(data[:]).Seconds() / 1e6
	if _, err := out.Write([]byte{' '}); err != nil {
		t.Fatal(err)
	}
	if f.turn == nil {
		row.Recovery = "n/a"
		return
	}
	if n := f.turn.Allocations(); n != 1 {
		t.Fatalf("before restart: %d allocations", n)
	}
	const window = 10 * time.Second
	start := time.Now()
	if deadline.Before(start.Add(window)) {
		t.Fatal("insufficient recovery budget")
	}
	f.turn.Restart(t)
	if n := f.turn.Allocations(); n != 0 {
		t.Fatalf("after restart: %d allocations", n)
	}
	if arm == "explicit" {
		f.client.Handover("loopback TURN restart")
	}
	for _, conn := range []net.Conn{client, server} {
		if err := conn.SetDeadline(start.Add(window)); err != nil {
			t.Fatal(err)
		}
	}
	err = roundTrip(client, server, recovery[:])
	elapsed := time.Since(start)
	if errors.Is(err, kcp.ErrIOTimeout) && elapsed >= window {
		row.Recovery = "timeout"
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if elapsed > window {
		row.Recovery = "timeout"
		return
	}
	if n := f.turn.Allocations(); n != 1 {
		t.Fatalf("recovered with %d allocations", n)
	}
	if listener.ActiveConnections() != 1 || len(accepted) != 0 {
		t.Fatal("expected original stream only")
	}
	row.Recovery = "ok"
	row.RecoveryMS = float64(elapsed) / 1e6
}

func roundTrip(client, server net.Conn, want []byte) error {
	got := make([]byte, len(want))
	for _, pair := range [][2]net.Conn{{client, server}, {server, client}} {
		if n, err := pair[0].Write(want); err != nil {
			return fmt.Errorf("write %d bytes: %w", n, err)
		} else if n != len(want) {
			return io.ErrShortWrite
		}
		if _, err := io.ReadFull(pair[1], got); err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return errors.New("mKCP payload mismatch")
		}
	}
	return nil
}

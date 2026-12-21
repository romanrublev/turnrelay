package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
)

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "xray-paired:", err)
		os.Exit(1)
	}
}

func run(parent context.Context, out io.Writer) error {
	// Xray's core.Dial connections ignore deadline setters. Cancel the
	// dispatch contexts to interrupt the links as well as the workers.
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()

	cert, err := obfs.GenerateServerCert()
	if err != nil {
		return fmt.Errorf("generate peer certificate: %w", err)
	}
	peer, err := obfs.Listen(obfs.ModeSRTP, loopback, obfs.ListenOptions{Cert: &cert})
	if err != nil {
		return fmt.Errorf("listen for SRTP: %w", err)
	}
	defer peer.Close()
	cfg := turnrelay.Config{
		TURNServer: loopback, TURNUsername: "example", TURNPassword: rand.Text(),
		Server: peer.Addr().(*net.UDPAddr).AddrPort(), ServerFingerprint: obfs.CertFingerprint(cert),
		Password: rand.Text(), Mode: turnrelay.ModeSRTP, Connections: 1,
	}
	relay, err := listenTURN(&cfg)
	if err != nil {
		return fmt.Errorf("start TURN: %w", err)
	}
	defer func() {
		if relay != nil {
			relay.Close()
		}
	}()

	server := mux.NewServer(mux.ServerOptions{
		Password: cfg.Password, AllocationIdleTimeout: 2 * time.Second,
	})
	defer server.Close()
	stop := context.AfterFunc(ctx, func() { server.Close() })
	defer stop()
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		return err
	}
	var handlers sync.WaitGroup
	acceptPair := func() error {
		for range 2 {
			conn, err := peer.Accept(ctx)
			if err != nil {
				return err
			}
			handlers.Go(func() { _ = server.Handle(ctx, conn) })
		}
		return nil
	}

	var flows [2]flow
	v, err := startXray(ctx, cfg, &flows)
	if err != nil {
		return fmt.Errorf("start Xray: %w", err)
	}
	closeXray := sync.OnceValue(v.Close)
	defer closeXray()
	for _, f := range flows {
		defer f.conn.Close()
	}
	if err := acceptPair(); err != nil {
		return fmt.Errorf("accept initial pair: %w", err)
	}
	before, err := exchange(flows, pipe, "before")
	if err != nil {
		return fmt.Errorf("before restart: %w", err)
	}
	if n := relay.AllocationCount(); n != 2 {
		return fmt.Errorf("before restart: got %d allocations, want 2", n)
	}
	fmt.Fprintln(out, "before restart: 2 allocations, 2 distinct sessions, both replies verified")

	var restarts [2]int
	for i, f := range flows {
		restarts[i] = f.dialer.Stats().Restarts
	}
	start := time.Now()
	if err := relay.Close(); err != nil {
		return fmt.Errorf("stop TURN: %w", err)
	}
	relay, err = listenTURN(&cfg)
	if err != nil {
		return fmt.Errorf("restart TURN: %w", err)
	}
	if n := relay.AllocationCount(); n != 0 {
		return fmt.Errorf("restarted TURN: got %d allocations, want 0", n)
	}
	fmt.Fprintln(out, "restarted TURN: 0 allocations")

	// A stale SRTP allocation can consume a reply. Let both old handlers
	// expire before telling the two workers to rebuild their paths.
	handlers.Wait()
	for _, f := range flows {
		f.dialer.Handover("local TURN restart")
	}
	if err := acceptPair(); err != nil {
		return fmt.Errorf("accept replacement pair: %w", err)
	}
	after, err := exchange(flows, pipe, "after")
	if err != nil {
		return fmt.Errorf("after handover: %w", err)
	}
	recovery := time.Since(start)
	for i, f := range flows {
		if f.dialer.Stats().Restarts <= restarts[i] {
			return fmt.Errorf("flow %d worker did not restart", i+1)
		}
	}
	if before != after {
		return fmt.Errorf("mux sessions changed from %v to %v", before, after)
	}
	if n := relay.AllocationCount(); n != 2 {
		return fmt.Errorf("after handover: got %d allocations, want 2", n)
	}
	fmt.Fprintf(out, "after handover: 2 allocations, same sessions, both replies verified, recovery=%s\n", recovery.Round(time.Millisecond))

	if err := closeXray(); err != nil {
		return fmt.Errorf("close Xray: %w", err)
	}
	// The handler cancels the dialers asynchronously. Check the relay while
	// it is still running, without explicitly closing either dialer.
	for relay.AllocationCount() != 0 || flows[0].dialer.Stats().Active != 0 || flows[1].dialer.Stats().Active != 0 {
		select {
		case <-ctx.Done():
			return fmt.Errorf("shutdown: %d TURN allocations left: %w", relay.AllocationCount(), ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	for i, f := range flows {
		if err := f.dialer.WaitReady(ctx, 1); err != net.ErrClosed {
			return fmt.Errorf("flow %d: expected closed worker pool, got %v", i+1, err)
		}
	}
	fmt.Fprintln(out, "Xray closed: 0 allocations, 0 active workers")
	return nil
}

func exchange(flows [2]flow, pipe net.PacketConn, phase string) ([2]net.Addr, error) {
	var sessions [2]net.Addr
	var buf [2048]byte
	requests := [2]string{"one " + phase, "two " + phase}
	for i, f := range flows {
		if _, err := f.conn.Write([]byte(requests[i])); err != nil {
			return sessions, fmt.Errorf("send flow %d: %w", i+1, err)
		}
		n, from, err := pipe.ReadFrom(buf[:])
		if err != nil {
			return sessions, fmt.Errorf("receive flow %d at peer: %w", i+1, err)
		}
		if string(buf[:n]) != requests[i] {
			return sessions, fmt.Errorf("peer got %q, want %q", buf[:n], requests[i])
		}
		sessions[i] = from
	}
	if sessions[0] == sessions[1] {
		return sessions, fmt.Errorf("flows share mux session %v", sessions[0])
	}
	// Queue the second reply first, then read the original flows in order.
	for i := len(flows) - 1; i >= 0; i-- {
		if _, err := pipe.WriteTo([]byte("reply "+requests[i]), sessions[i]); err != nil {
			return sessions, fmt.Errorf("send reply %d: %w", i+1, err)
		}
	}
	for i, f := range flows {
		n, err := f.conn.Read(buf[:])
		if err != nil {
			return sessions, fmt.Errorf("read reply %d: %w", i+1, err)
		}
		if want := "reply " + requests[i]; string(buf[:n]) != want {
			return sessions, fmt.Errorf("flow %d got %q, want %q", i+1, buf[:n], want)
		}
	}
	return sessions, nil
}

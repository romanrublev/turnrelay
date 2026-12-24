// A loopback-only Xray mKCP client and listener using the paired FinalMask.
// The network listeners, issuer and credentials live only for this run.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/romanrublev/turnrelay"
	mask "github.com/romanrublev/turnrelay/experiments/xray-finalmask"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
	"github.com/xtls/xray-core/transport/internet/stat"
)

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "xray-dynamic:", err)
		os.Exit(1)
	}
}

func run(parent context.Context, out io.Writer) error {
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()
	i := &issuer{token: rand.Text()}
	for n, ttl := range []int{4, 5, 60} {
		a, err := localTURN(ttl)
		if err != nil {
			return err
		}
		defer a.server.Close()
		i.routes[n] = a
	}
	https := httptest.NewTLSServer(i)
	defer https.Close()
	manager, err := i.manager(https)
	if err != nil {
		return err
	}

	// Paired server. Pin this run's DTLS certificate on the client.
	cert, err := obfs.GenerateServerCert()
	if err != nil {
		return err
	}
	exit, err := obfs.Listen(obfs.ModeSRTP, loopback, obfs.ListenOptions{Cert: &cert})
	if err != nil {
		return err
	}
	defer exit.Close()
	password := rand.Text()
	peer := exit.Addr().(*net.UDPAddr).AddrPort()
	server, serverMask, err := mask.NewServer(mux.ServerOptions{
		Password: password, SinglePath: true, AllocationIdleTimeout: 2 * time.Second,
	}, peer)
	if err != nil {
		return err
	}
	var handlers sync.WaitGroup
	defer func() {
		cancel()
		server.Close()
		handlers.Wait()
	}()
	handlers.Go(func() {
		for {
			path, err := exit.Accept(ctx)
			if err != nil {
				return
			}
			handlers.Go(func() { _ = server.Handle(ctx, path) })
		}
	})
	dest := xnet.DestinationFromAddr(exit.Addr())
	accepted := make(chan net.Conn, 1)
	var streams atomic.Int32
	listener, err := kcp.NewListener(ctx, dest.Address, dest.Port, &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(), FinalMask: serverMask,
	}, func(_ context.Context, conn stat.Connection) {
		if streams.Add(1) == 1 {
			accepted <- conn
		}
	})
	if err != nil {
		return err
	}
	defer listener.Close()

	// The client gets a new account from the issuer on each renewal.
	d, err := tr.New(tr.Config{
		Server: peer, ServerFingerprint: obfs.CertFingerprint(cert),
		Password: password, Mode: tr.ModeSRTP, Connections: 1,
		Fetcher: manager.Fetch, Sources: []string{"primary"},
		TURNTransport: tr.TransportUDP,
		TURNFallbacks: []tr.TURNEndpoint{{Source: "backup", Transport: tr.TransportUDP}},
	})
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Start(ctx); err != nil {
		return err
	}
	if err := d.WaitReady(ctx, 1); err != nil {
		return err
	}
	client, err := kcp.DialKCP(ctx, dest, &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(), FinalMask: mask.ClientWithRecovery(d),
	})
	if err != nil {
		return err
	}
	defer client.Close()
	deadline, _ := ctx.Deadline()
	if err := client.SetDeadline(deadline); err != nil {
		return err
	}
	if n, err := client.Write([]byte("open")); err != nil {
		return err
	} else if n != 4 {
		return io.ErrShortWrite
	}
	var remote net.Conn
	select {
	case remote = <-accepted:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer remote.Close()
	if err := remote.SetDeadline(deadline); err != nil {
		return err
	}
	if err := receive(remote, []byte("open")); err != nil {
		return err
	}
	labels := []string{"initial allocation", "new account and relay", "backup after HTTP 429"}
	phase := 0
	// Keep using both original endpoints. Require fresh data after each
	// allocation is ready, without requesting a handover or redialing.
	for phase < len(labels) {
		st := d.Stats()
		if st.Restarts > phase {
			return fmt.Errorf("unexpected restart at phase %d", phase)
		}
		ready := st.Restarts == phase && st.Active == 1 && i.routes[phase].server.AllocationCount() == 1
		if err := exchange(client, remote); err != nil {
			return err
		}
		if streams.Load() != 1 || listener.ActiveConnections() != 1 {
			return errors.New("mKCP stream replaced")
		}
		if ready {
			fmt.Fprintf(out, "%s — verified both directions on the original stream\n", labels[phase])
			phase++
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(60 * time.Millisecond):
		}
	}
	if i.primary.Load() != 3 || i.backup.Load() != 1 || d.Stats().Restarts != 2 || d.Stats().RefreshPausedUntil.IsZero() {
		return errors.New("unexpected issuer or allocation sequence")
	}
	return nil
}

func exchange(client, remote net.Conn) error {
	for _, pair := range [][2]net.Conn{{client, remote}, {remote, client}} {
		payload := make([]byte, 4096)
		rand.Read(payload)
		if n, err := pair[0].Write(payload); err != nil {
			return err
		} else if n != len(payload) {
			return io.ErrShortWrite
		}
		if err := receive(pair[1], payload); err != nil {
			return err
		}
	}
	return nil
}

func receive(conn net.Conn, want []byte) error {
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("mKCP payload mismatch")
	}
	return nil
}

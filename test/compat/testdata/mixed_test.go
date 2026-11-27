// Each endpoint runs in its own process with its own version of TurnRelay.
package mixed_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"testing"
	"time"

	tr "github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/relay/turntest"
)

type endpoint struct {
	Address     netip.AddrPort
	Fingerprint []byte
}

const password = "loopback-fixture"

func TestMixedPeer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cert, err := obfs.GenerateServerCert()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := obfs.Listen(obfs.ModeSRTP, "127.0.0.1:0", obfs.ListenOptions{Cert: &cert})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	server := mux.NewServer(mux.ServerOptions{Password: password})
	defer server.Close()
	if err := json.NewEncoder(os.Stdout).Encode(endpoint{listener.Addr().(*net.UDPAddr).AddrPort(), obfs.CertFingerprint(cert)}); err != nil {
		t.Fatal(err)
	}
	c, err := listener.Accept(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Handle(ctx, c) }()
	pipe := server.PacketConn()
	deadline, _ := ctx.Deadline()
	if err := pipe.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var buf [2048]byte
	for {
		n, addr, err := pipe.ReadFrom(buf[:])
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(buf[:n], []byte("finished")) {
			return
		}
		if _, err := pipe.WriteTo(buf[:n], addr); err != nil {
			t.Fatal(err)
		}
	}
}

// Both revisions accept the zero destination to select the configured peer.
// Type inference covers the transition from sing metadata to netip.AddrPort.
func dial[T any](ctx context.Context, open func(context.Context, string, T) (net.Conn, error)) (net.Conn, error) {
	var zero T
	return open(ctx, "udp", zero)
}

func TestMixedClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Getenv("MIXED_PEER"), "-test.run=^TestMixedPeer$", "-test.timeout=25s")
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	var ep endpoint
	if err := json.NewDecoder(stdout).Decode(&ep); err != nil {
		t.Fatal(err)
	}
	if !ep.Address.Addr().IsLoopback() || len(ep.Fingerprint) != 32 {
		t.Fatal("invalid fixture endpoint")
	}
	ts := turntest.Start(t)
	d, err := tr.New(tr.Config{
		Provider: "static", TURNServer: ts.Addr(), TURNUsername: ts.Username, TURNPassword: ts.Password,
		Server: ep.Address, ServerFingerprint: ep.Fingerprint, Password: password, Connections: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.WaitReady(ctx, 1); err != nil {
		t.Fatal(err)
	}
	c, err := dial(ctx, d.DialContext)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [2048]byte
	for i, n := range []int{1, 4, 127, 1200, 1400} {
		payload := bytes.Repeat([]byte{byte(i + 1)}, n)
		if _, err := c.Write(payload); err != nil {
			t.Fatal(err)
		}
		got, err := c.Read(b[:])
		if err != nil || !bytes.Equal(b[:got], payload) {
			t.Fatalf("size %d: got %d, err %v", n, got, err)
		}
		t.Logf("verified %d bytes", n)
	}
	if _, err := c.Write([]byte("finished")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(os.Stderr, stdout); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

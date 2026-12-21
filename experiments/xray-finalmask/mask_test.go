package finalmask

import (
	"bytes"
	"errors"
	"net"
	"testing"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
)

func TestFinalMaskDatagrams(t *testing.T) {
	f := loopback(t)
	server, err := f.serverMask.ListenUDP(f.ctx, f.dest.RawNetAddr())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	other := f.dest
	other.Port++
	if conn, err := f.clientMask.DialUDP(f.ctx, other); !errors.Is(err, turnrelay.ErrPeer) || conn != nil {
		t.Fatalf("dialed unexpected destination: %v, %v", conn, err)
	}
	client, err := f.clientMask.DialUDP(f.ctx, f.dest)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	deadline, _ := f.ctx.Deadline()
	if err := server.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := client.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, MaxPacket+1)
	var peer net.Addr
	for _, p := range [][]byte{
		{0}, mux.EncodeHello([16]byte{}), mux.EncodeProbe(1), mux.EncodeAuth(make([]byte, 16)),
		bytes.Repeat([]byte{0xff}, MaxPacket),
	} {
		if n, err := client.Write(p); err != nil || n != len(p) {
			t.Fatalf("client write: %d bytes, %v", n, err)
		}
		var n int
		n, peer, err = server.ReadFrom(buf)
		if err != nil || !bytes.Equal(buf[:n], p) {
			t.Fatalf("server read: got %d bytes, want %d, error %v", n, len(p), err)
		}
		if n, err := server.WriteTo(p, peer); err != nil || n != len(p) {
			t.Fatalf("server write: %d bytes, %v", n, err)
		}
		clear(buf)
		if n, err := client.Read(buf); err != nil || !bytes.Equal(buf[:n], p) {
			t.Fatalf("client read: got %d bytes, want %d, error %v", n, len(p), err)
		}
	}
	if _, err := server.WriteTo([]byte{1}, f.dest.RawNetAddr()); !errors.Is(err, turnrelay.ErrPeer) {
		t.Fatalf("server accepted unexpected peer: %v", err)
	}
	for _, p := range [][]byte{nil, buf} {
		if _, err := client.Write(p); !errors.Is(err, mux.ErrDatagramSize) {
			t.Fatalf("client write of %d bytes: %v", len(p), err)
		}
		if _, err := server.WriteTo(p, peer); !errors.Is(err, mux.ErrDatagramSize) {
			t.Fatalf("server write of %d bytes: %v", len(p), err)
		}
	}
}

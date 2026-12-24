package mux_test

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/romanrublev/turnrelay/mux"
)

func TestSinglePathAdmission(t *testing.T) {
	s := mux.NewServer(mux.ServerOptions{Password: "pw", SinglePath: true})
	defer s.Close()
	pc := s.PacketConn()
	deadline := time.Now().Add(5 * time.Second)
	if err := pc.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	id := [16]byte{1}
	open := func(session [16]byte) (net.Conn, <-chan error) {
		t.Helper()
		client, server := net.Pipe()
		t.Cleanup(func() { client.Close() })
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.Handle(t.Context(), server) }()
		if _, err := client.Write(mux.EncodeHello(session)); err != nil {
			t.Fatal(err)
		}
		return client, done
	}
	auth := func(c net.Conn, session [16]byte, pw string) {
		t.Helper()
		if _, err := c.Write(mux.EncodeAuth(mux.AuthTag(pw, session))); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(c net.Conn, session [16]byte) {
		t.Helper()
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 16)
		n, from, err := pc.ReadFrom(b)
		if err != nil || from != mux.SessionAddr(session) || string(b[:n]) != "ping" {
			t.Fatalf("invalid uplink %v %v", from, err)
		}
		if _, err := pc.WriteTo([]byte("reply"), from); err != nil {
			t.Fatal(err)
		}
		n, err = c.Read(b)
		if err != nil || string(b[:n]) != "reply" {
			t.Fatalf("invalid downlink: %v", err)
		}
	}
	wait := func(done <-chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(time.Second):
			t.Fatal("handler did not stop")
			return nil
		}
	}
	first, retired := open(id)
	auth(first, id, "pw")
	verify(first, id)
	otherID := [16]byte{2}
	other, _ := open(otherID)
	auth(other, otherID, "pw")
	verify(other, otherID)
	bad, rejected := open(id)
	auth(bad, id, "wrong")
	if !errors.Is(wait(rejected), mux.ErrAuth) {
		t.Fatal("expected authentication error")
	}
	verify(first, id)
	late, stale := open(id)
	next, _ := open(id)
	auth(next, id, "pw")
	wait(retired)
	verify(next, id)
	auth(late, id, "pw")
	if !errors.Is(wait(stale), net.ErrClosed) {
		t.Fatal("late authentication replaced new owner")
	}
	verify(next, id)
	verify(other, otherID)
}

package exit

import (
	"errors"
	"net"
	"syscall"
	"testing"
)

// Occupy the first candidate port on IPv4 just before the wildcard bind.
// This forces the collision without depending on Darwin's random port choice.
func TestAssocAvoidsOccupiedIPv4Port(t *testing.T) {
	for _, bind := range []string{"", "0.0.0.0", "::"} {
		t.Run("bind="+bind, func(t *testing.T) {
			left, right := newLossyPair(0, 7)
			s := NewServer(left, ServerOptions{Bind: bind})
			defer func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
				s.workers.Wait()
			}()
			var held net.PacketConn
			s.lc.Control = func(_, addr string, _ syscall.RawConn) error {
				_, port, err := net.SplitHostPort(addr)
				if err != nil || port == "0" || held != nil {
					return err
				}
				held, err = net.ListenPacket("udp4", net.JoinHostPort("127.0.0.1", port))
				if err == nil {
					t.Cleanup(func() {
						if err := held.Close(); err != nil {
							t.Error(err)
						}
					})
				}
				return err
			}
			a, err := s.assocFor(t.Context(), right.LocalAddr(), 1, s.udpPipe)
			if err != nil {
				t.Fatal(err)
			}
			if held == nil {
				t.Fatal("association used an unchecked wildcard port")
			}
			if a.pc.LocalAddr().(*net.UDPAddr).Port == held.LocalAddr().(*net.UDPAddr).Port {
				t.Fatalf("association %s shares port with %s", a.pc.LocalAddr(), held.LocalAddr())
			}
		})
	}
}

func TestAssocUDPBindErrors(t *testing.T) {
	for _, tc := range []struct {
		name, bind string
		failure    error
		wantCalls  int
	}{
		{"persistent conflict", "", syscall.EADDRINUSE, 4},
		{"other error", "", syscall.EACCES, 1},
		{"specific address", "127.0.0.1", syscall.EADDRINUSE, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{o: ServerOptions{Bind: tc.bind}}
			var calls int
			s.lc.Control = func(_, addr string, _ syscall.RawConn) error {
				_, port, err := net.SplitHostPort(addr)
				if err != nil || tc.bind == "" && port == "0" {
					return err
				}
				calls++
				return tc.failure
			}
			pc, err := s.listenAssocUDP(t.Context())
			if pc != nil {
				pc.Close()
				t.Fatal("bound a socket despite a bind error")
			}
			if !errors.Is(err, tc.failure) || calls != tc.wantCalls {
				t.Fatalf("got %v after %d calls, want %v after %d", err, calls, tc.failure, tc.wantCalls)
			}
		})
	}
}

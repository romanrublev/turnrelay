// Package turntest provides a local Pion TURN server with test credentials.
package turntest

import (
	"net"
	"sync/atomic"
	"testing"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
)

type Server struct {
	addr     string
	Username string
	Password string
	Realm    string
	allocs   atomic.Pointer[atomic.Int32]
	quota    atomic.Int32
	srv      *turn.Server
}

func (s *Server) Addr() string     { return s.addr }
func (s *Server) Allocations() int { return int(s.allocs.Load().Load()) }
func (s *Server) SetQuota(n int)   { s.quota.Store(int32(n)) }

func Start(t testing.TB) *Server {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{addr: pc.LocalAddr().String(), Username: "user", Password: "pass", Realm: "turnrelay.test"}
	s.quota.Store(1 << 30)
	s.start(t, pc, nil)
	return s
}

// start builds the pion server bound to pc and registers cleanup. It is
// factored out so Restart can rebuild the server on the same address.
func (s *Server) start(t testing.TB, pc net.PacketConn, ln net.Listener) {
	t.Helper()
	key := turn.GenerateAuthKey(s.Username, s.Realm, s.Password)
	// Pion may deliver a deletion after Close returns. Capture the count
	// of this instance so a late callback cannot change the next one's quota.
	count := new(atomic.Int32)
	cfg := turn.ServerConfig{
		Realm:         s.Realm,
		LoggerFactory: logging.NewDefaultLoggerFactory(),
		AuthHandler: func(ra *turn.RequestAttributes) (string, []byte, bool) {
			if ra.Username == s.Username && ra.Realm == s.Realm {
				return ra.Username, key, true
			}
			return "", nil, false
		},
		QuotaHandler: func(string, string, net.Addr) bool {
			return count.Load() < s.quota.Load()
		},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(_, _ net.Addr, _, _, _ string, _ net.Addr, _ int) { count.Add(1) },
			OnAllocationDeleted: func(_, _ net.Addr, _, _, _ string) { count.Add(-1) },
		},
	}
	generator := &turn.RelayAddressGeneratorStatic{RelayAddress: net.ParseIP("127.0.0.1"), Address: "127.0.0.1"}
	if pc != nil {
		cfg.PacketConnConfigs = []turn.PacketConnConfig{{PacketConn: pc, RelayAddressGenerator: generator}}
	} else {
		cfg.ListenerConfigs = []turn.ListenerConfig{{Listener: ln, RelayAddressGenerator: generator}}
	}
	srv, err := turn.NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.srv = srv
	s.allocs.Store(count)
	t.Cleanup(func() {
		if s.srv == srv {
			_ = srv.Close()
		}
	})
}

// Restart closes the running server and its socket, then re-listens on the
// same address and rebuilds the server with the same credentials. Callers
// use this to exercise reconnect behavior against a relay that reboots
// without changing address.
func (s *Server) Restart(t testing.TB) {
	t.Helper()
	if err := s.srv.Close(); err != nil {
		t.Fatal(err)
	}
	pc, err := net.ListenPacket("udp4", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	s.start(t, pc, nil)
}

// StartTCP accepts TURN over TCP. The relay-to-peer leg remains UDP.
func StartTCP(t testing.TB) *Server {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{addr: l.Addr().String(), Username: "user", Password: "pass", Realm: "turnrelay.test"}
	s.quota.Store(1 << 30)
	s.start(t, nil, l)
	return s
}

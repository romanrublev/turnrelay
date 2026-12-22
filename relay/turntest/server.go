// Package turntest provides a local Pion TURN server with test credentials.
package turntest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/logging"
	"github.com/pion/turn/v5"
)

type Server struct {
	addr      string
	Username  string
	Password  string
	Realm     string
	allocs    atomic.Pointer[atomic.Int32]
	quota     atomic.Int32
	srv       *turn.Server
	stream    bool
	tlsConfig *tls.Config
}

func (s *Server) Addr() string     { return s.addr }
func (s *Server) Allocations() int { return int(s.allocs.Load().Load()) }
func (s *Server) SetQuota(n int)   { s.quota.Store(int32(n)) }

func Start(t testing.TB) *Server {
	t.Helper()
	return newServer(t, false, nil)
}

// StartTCP accepts TURN over TCP. The relay-to-peer leg remains UDP.
func StartTCP(t testing.TB) *Server {
	t.Helper()
	return newServer(t, true, nil)
}

// StartTLS accepts TURN over TLS with a fresh certificate valid for
// example.com and 127.0.0.1. Only the returned pool trusts this certificate.
func StartTLS(t testing.TB) (*Server, *x509.CertPool) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{"example.com"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	cfg := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	return newServer(t, true, cfg), roots
}

func newServer(t testing.TB, stream bool, cfg *tls.Config) *Server {
	t.Helper()
	s := &Server{addr: "127.0.0.1:0", Username: "user", Password: "pass", Realm: "turnrelay.test", stream: stream, tlsConfig: cfg}
	s.quota.Store(1 << 30)
	s.start(t)
	t.Cleanup(func() { _ = s.srv.Close() })
	return s
}

func (s *Server) start(t testing.TB) {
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
	if s.stream {
		ln, err := net.Listen("tcp4", s.addr)
		if err != nil {
			t.Fatal(err)
		}
		if s.srv == nil {
			s.addr = ln.Addr().String()
		}
		ln = &streamListener{Listener: ln, active: make(map[net.Conn]struct{})}
		if s.tlsConfig != nil {
			ln = tls.NewListener(ln, s.tlsConfig)
		}
		cfg.ListenerConfigs = []turn.ListenerConfig{{Listener: ln, RelayAddressGenerator: generator}}
	} else {
		pc, err := net.ListenPacket("udp4", s.addr)
		if err != nil {
			t.Fatal(err)
		}
		if s.srv == nil {
			s.addr = pc.LocalAddr().String()
		}
		cfg.PacketConnConfigs = []turn.PacketConnConfig{{PacketConn: pc, RelayAddressGenerator: generator}}
	}
	srv, err := turn.NewServer(cfg)
	if err != nil {
		if s.stream {
			_ = cfg.ListenerConfigs[0].Listener.Close()
		} else {
			_ = cfg.PacketConnConfigs[0].PacketConn.Close()
		}
		t.Fatal(err)
	}
	s.srv = srv
	s.allocs.Store(count)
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
	s.start(t)
}

// Closing a Pion server closes its listener, but a listener normally leaves
// accepted connections open. Drop them too so Restart simulates a reboot.
type streamListener struct {
	net.Listener
	mu     sync.Mutex
	active map[net.Conn]struct{}
}

func (l *streamListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active == nil {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	l.active[c] = struct{}{}
	return &streamConn{c, l}, nil
}

type streamConn struct {
	net.Conn
	listener *streamListener
}

func (c *streamConn) Close() error {
	err := c.Conn.Close()
	c.listener.mu.Lock()
	delete(c.listener.active, c.Conn)
	c.listener.mu.Unlock()
	return err
}

func (l *streamListener) Close() error {
	err := l.Listener.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.active {
		_ = c.Close()
	}
	l.active = nil
	return err
}

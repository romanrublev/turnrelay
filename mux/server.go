package mux

import (
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"sync"
	"time"

	"github.com/pion/transport/v5/deadline"
)

// SessionAddr identifies one client session on the server-side pipe. It is
// the net.Addr the exit layer (and KCP) keys sessions by.
type SessionAddr [16]byte

func (a SessionAddr) Network() string { return "turnrelay" }
func (a SessionAddr) String() string  { return hex.EncodeToString(a[:]) }

var ErrAuth = errors.New("mux: allocation failed authentication")

type ServerOptions struct {
	// Password is required: an allocation must present a valid auth frame
	// after its hello or it is closed.
	Password string
	// SinglePath retires a session's previous allocation when a newer
	// Handle authenticates. Enable only if every client uses one worker.
	// The default stripes downlink packets over all live allocations.
	SinglePath bool
	// AllocationIdleTimeout closes an authenticated allocation after this
	// long without an inbound frame, including probes. Defaults to 90s.
	AllocationIdleTimeout time.Duration
	// ZombieAfter drops a session that has had no live allocation for this
	// long (default 120s).
	ZombieAfter   time.Duration
	UplinkQueue   int // merged uplink depth, default 2048
	DownlinkQueue int // per-session downlink depth, default 2048
	Logf          func(string, ...any)
}

func (o *ServerOptions) defaults() {
	if o.AllocationIdleTimeout <= 0 {
		o.AllocationIdleTimeout = 90 * time.Second // three default hello intervals
	}
	if o.ZombieAfter == 0 {
		o.ZombieAfter = 120 * time.Second
	}
	if o.UplinkQueue == 0 {
		o.UplinkQueue = 2048
	}
	if o.DownlinkQueue == 0 {
		o.DownlinkQueue = 2048
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
}

type serverPacket struct {
	b    []byte
	addr SessionAddr
}

type serverSession struct {
	addr SessionAddr
	down chan []byte
	// live and lastLive are guarded by Server.mu, not atomics: reap() must
	// observe the live-count-drops-to-zero transition and the lastLive
	// timestamp it produces as one consistent snapshot, which two
	// independent atomics cannot guarantee across a preemption.
	live     int
	lastLive int64  // unix nanos when live last dropped to zero
	latest   uint64 // newest authenticated Handle admission for SinglePath
	retire   context.CancelFunc
}

// Server is the server-side twin of Pool: it takes allocation conns (one per
// obfuscated session from the relay), authenticates them, groups them by
// session and presents every session as one datagram pipe through
// PacketConn.
type Server struct {
	o        ServerOptions
	up       chan serverPacket
	mu       sync.Mutex
	sessions map[SessionAddr]*serverSession
	lifetime context.Context
	stop     context.CancelFunc
	handlers sync.WaitGroup
	admitted uint64
	once     sync.Once
}

func NewServer(o ServerOptions) *Server {
	o.defaults()
	s := &Server{o: o, up: make(chan serverPacket, o.UplinkQueue), sessions: map[SessionAddr]*serverSession{}}
	s.lifetime, s.stop = context.WithCancel(context.Background())
	s.handlers.Go(s.reap)
	return s
}

func (s *Server) Close() error {
	s.once.Do(func() {
		// Serialize shutdown with admission. No new handler may call Add once Wait begins.
		s.mu.Lock()
		s.stop()
		s.mu.Unlock()
		s.handlers.Wait()
		// An admitted handler could still join while shutdown was in progress.
		s.mu.Lock()
		clear(s.sessions)
		s.mu.Unlock()
	})
	return nil
}

func (s *Server) join(addr SessionAddr, admission uint64, retire context.CancelFunc) *serverSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[addr]
	if !ok {
		sess = &serverSession{addr: addr, down: make(chan []byte, s.o.DownlinkQueue)}
		s.sessions[addr] = sess
		s.o.Logf("mux: session %s opened", addr)
	}
	if s.o.SinglePath {
		if admission <= sess.latest {
			return nil
		}
		if sess.retire != nil {
			sess.retire()
		}
		sess.latest, sess.retire = admission, retire
	}
	sess.live++
	return sess
}

func (s *Server) leave(sess *serverSession) {
	s.mu.Lock()
	sess.live--
	if sess.live == 0 {
		sess.retire = nil
		sess.lastLive = time.Now().UnixNano()
	}
	s.mu.Unlock()
}

func (s *Server) lookup(addr SessionAddr) *serverSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[addr]
}

// reap drops sessions with no live allocation for ZombieAfter.
func (s *Server) reap() {
	t := time.NewTicker(s.o.ZombieAfter / 4)
	defer t.Stop()
	for {
		select {
		case <-s.lifetime.Done():
			return
		case now := <-t.C:
			s.mu.Lock()
			for addr, sess := range s.sessions {
				if sess.live == 0 && now.UnixNano()-sess.lastLive > int64(s.o.ZombieAfter) {
					delete(s.sessions, addr)
					s.o.Logf("mux: session %s reaped", addr)
				}
			}
			s.mu.Unlock()
		}
	}
}

// Handle runs one allocation conn until it fails or ctx ends: it expects a
// hello, then an auth frame, then relays payload up and stripes downlink
// datagrams from the session queue, echoing probes.
func (s *Server) Handle(ctx context.Context, conn net.Conn) error {
	s.mu.Lock()
	if s.lifetime.Err() != nil {
		s.mu.Unlock()
		_ = conn.Close()
		return net.ErrClosed
	}
	s.handlers.Add(1)
	// Order admissions before reading either frame. An older, slow
	// authentication must never displace a newer authenticated path.
	s.admitted++
	admission := s.admitted
	s.mu.Unlock()
	defer s.handlers.Done()
	defer conn.Close()
	// Own the connection from the first byte, even before authentication.
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	detach := context.AfterFunc(s.lifetime, cancel)
	defer detach()
	interrupt := context.AfterFunc(wctx, func() { _ = conn.Close() })
	defer interrupt()
	buf := make([]byte, 65535)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := conn.Read(buf)
	if err != nil {
		return err
	}
	session, ok := ParseHello(buf[:n])
	if !ok {
		return errors.New("mux: first frame is not a hello")
	}
	n, err = conn.Read(buf)
	if err != nil {
		return err
	}
	tag, ok := ParseAuth(buf[:n])
	if !ok || !VerifyAuth(s.o.Password, session, tag) {
		s.o.Logf("mux: auth failed for an allocation from %s", conn.RemoteAddr())
		return ErrAuth
	}
	_ = conn.SetReadDeadline(time.Time{})

	// A lost SRTP peer need not send a close notification. Cancel both
	// directions even if the reader is parked on a full uplink queue.
	// Handle owns the connection and releases its source on return.
	idle := time.AfterFunc(s.o.AllocationIdleTimeout, cancel)
	defer idle.Stop()
	if err := wctx.Err(); err != nil {
		return err
	}
	sess := s.join(SessionAddr(session), admission, cancel)
	if sess == nil {
		return net.ErrClosed
	}
	defer s.leave(sess)
	errCh := make(chan error, 2)

	// downlink: steal from the session queue
	go func() {
		for {
			select {
			case <-wctx.Done():
				errCh <- nil
				return
			case pkt := <-sess.down:
				if wctx.Err() != nil {
					s.requeue(sess, pkt)
					errCh <- nil
					return
				}
				if _, err := conn.Write(pkt); err != nil {
					s.requeue(sess, pkt)
					errCh <- err
					return
				}
			}
		}
	}()

	// uplink: control frames consumed here, payload to the merged queue
	go func() {
		rbuf := make([]byte, 65535)
		for {
			n, err := conn.Read(rbuf)
			if err != nil {
				errCh <- err
				return
			}
			if n == 0 {
				continue
			}
			idle.Reset(s.o.AllocationIdleTimeout)
			if IsControl(rbuf[:n]) {
				if _, ok := ParseProbe(rbuf[:n]); ok {
					_, _ = conn.Write(rbuf[:n])
				}
				continue
			}
			pkt := make([]byte, n)
			copy(pkt, rbuf[:n])
			select {
			case s.up <- serverPacket{b: pkt, addr: sess.addr}:
			case <-wctx.Done():
				errCh <- nil
				return
			}
		}
	}()

	err = <-errCh
	cancel()
	<-errCh // join both I/O owners before leaving the session
	return err
}

// requeue hands a datagram a dying allocation could not send back to the
// session for a live one; it is dropped if the queue is full.
func (s *Server) requeue(sess *serverSession, pkt []byte) {
	select {
	case sess.down <- pkt:
	default:
	}
}

// PacketConn presents every session as one net.PacketConn keyed by
// SessionAddr, the shape kcp.ServeConn wants.
func (s *Server) PacketConn() net.PacketConn {
	return &serverPacketConn{s: s, dl: deadline.New()}
}

type serverPacketConn struct {
	s  *Server
	dl *deadline.Deadline
}

func (p *serverPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	if p.s.lifetime.Err() != nil {
		return 0, nil, net.ErrClosed
	}
	select {
	case pkt := <-p.s.up:
		return copy(b, pkt.b), pkt.addr, nil
	case <-p.s.lifetime.Done():
		return 0, nil, net.ErrClosed
	case <-p.dl.Done():
		return 0, nil, os.ErrDeadlineExceeded
	}
}

func (p *serverPacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	if p.s.lifetime.Err() != nil {
		return 0, net.ErrClosed
	}
	if len(b) == 0 || len(b) > MaxPayload {
		return 0, ErrDatagramSize
	}
	if IsControl(b) {
		return 0, ErrReservedFrame
	}
	sa, ok := addr.(SessionAddr)
	if !ok {
		return 0, errors.New("mux: WriteTo needs a SessionAddr")
	}
	sess := p.s.lookup(sa)
	if sess == nil {
		return 0, net.ErrClosed
	}
	pkt := make([]byte, len(b))
	copy(pkt, b)
	select {
	case sess.down <- pkt:
	case <-p.s.lifetime.Done():
		return 0, net.ErrClosed
	default:
		// full: datagram semantics, drop
	}
	return len(b), nil
}

func (p *serverPacketConn) Close() error                      { return p.s.Close() }
func (p *serverPacketConn) LocalAddr() net.Addr               { return SessionAddr{} }
func (p *serverPacketConn) SetDeadline(t time.Time) error     { p.dl.Set(t); return nil }
func (p *serverPacketConn) SetReadDeadline(t time.Time) error { p.dl.Set(t); return nil }
func (p *serverPacketConn) SetWriteDeadline(time.Time) error  { return nil }

// HasSession reports whether a session still owns its server queue, including
// the grace period between allocations during network handover.
func (p *serverPacketConn) HasSession(addr net.Addr) bool {
	sa, ok := addr.(SessionAddr)
	return ok && p.s.lifetime.Err() == nil && p.s.lookup(sa) != nil
}

package exit

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/xtaci/kcp-go/v5"
	"github.com/xtaci/smux"
)

var ErrPrivateDestination = errors.New("exit: destination is private, loopback or link-local")

type ServerOptions struct {
	DialTimeout  time.Duration // per destination dial, default 10s
	MaxStreams   int           // concurrent streams per session, default 256
	AllowPrivate bool          // serve private/loopback/link-local destinations
	Bind         string        // optional local address for outbound sockets
	UDPTimeout   time.Duration // idle timeout per UDP association, default 60s
	// Resolver resolves an FQDN destination to IPs. nil uses the system
	// resolver. It runs off the shared UDP read loop (per association), so a
	// slow lookup stalls only its own association, never other sessions.
	Resolver func(ctx context.Context, host string) ([]netip.Addr, error)
	Logf     func(string, ...any)
}

func (o *ServerOptions) defaults() {
	if o.DialTimeout == 0 {
		o.DialTimeout = 10 * time.Second
	}
	if o.MaxStreams == 0 {
		o.MaxStreams = 256
	}
	if o.UDPTimeout <= 0 {
		o.UDPTimeout = 60 * time.Second
	}
	if o.Resolver == nil {
		o.Resolver = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
}

// Server terminates the exit protocol on a multi-session PacketConn (one
// peer address per client session) and dials out: smux streams over KCP for
// TCP, framed datagrams for UDP.
type Server struct {
	o       ServerOptions
	demux   *Demux
	udpPipe *fecConn       // demux.UDP() wrapped in adaptive FEC (realtime flush)
	useq    *flowSequencer // per-flow send sequence for UDP reordering (replies)
	dialer  net.Dialer
	lc      net.ListenConfig
	amu     sync.Mutex
	assocs  map[string]*assoc
	once    sync.Once
	closed  chan struct{}
	running sync.WaitGroup
	workers sync.WaitGroup
	started bool // protected by amu
}

// maxAssocCache bounds the per-association resolve cache so a client naming
// many distinct destinations cannot grow it without limit.
const maxAssocCache = 512

type assoc struct {
	peer   net.Addr
	id     uint16
	pc     net.PacketConn
	last   atomic.Int64
	out    chan udpItem              // datagrams awaiting resolve and forward
	cache  map[string]netip.AddrPort // dest.String() -> checked target; only the send goroutine touches it
	done   <-chan struct{}
	cancel context.CancelFunc
	once   sync.Once
}

// stop closes the association's socket and signals its goroutines to exit,
// exactly once.
func (a *assoc) stop() {
	a.once.Do(func() {
		a.cancel()
		_ = a.pc.Close()
	})
}

// target resolves and policy-checks a destination, caching the result per
// association so repeat datagrams to the same destination skip DNS. Only the
// association's send goroutine calls it, so the cache needs no lock.
func (a *assoc) target(ctx context.Context, s *Server, dest M.Socksaddr) (netip.AddrPort, error) {
	key := dest.String()
	if t, ok := a.cache[key]; ok {
		return t, nil
	}
	rctx, cancel := context.WithTimeout(ctx, s.o.DialTimeout)
	defer cancel()
	t, err := s.resolveChecked(rctx, dest)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if len(a.cache) < maxAssocCache {
		a.cache[key] = t
	}
	return t, nil
}

func NewServer(pc net.PacketConn, o ServerOptions) *Server {
	o.defaults()
	s := &Server{o: o, demux: NewDemux(pc), assocs: map[string]*assoc{}, closed: make(chan struct{})}
	// FEC-protect the UDP passthrough (adaptive block FEC, short flush), the
	// mirror of the client's udpPipe, so datagram apps get loss recovery.
	s.udpPipe = newRealtimeFECConn(s.demux.UDP(), s.demux.LossRate)
	s.useq = newFlowSequencer()
	if o.Bind != "" {
		if ip := net.ParseIP(o.Bind); ip != nil {
			s.dialer.LocalAddr = &net.TCPAddr{IP: ip}
		}
	}
	return s
}

func (s *Server) shutdown() {
	s.once.Do(func() {
		close(s.closed)
		if s.udpPipe != nil {
			_ = s.udpPipe.Close()
		}
		_ = s.demux.Close()
		s.amu.Lock()
		for _, a := range s.assocs {
			a.stop()
		}
		clear(s.assocs)
		s.amu.Unlock()
	})
}

func (s *Server) Close() error {
	s.shutdown()
	s.running.Wait()
	return nil
}

// Serve blocks until ctx ends or the pipe fails. Shutdown joins the
// sessions, their streams, and both workers of each UDP association.
func (s *Server) Serve(ctx context.Context) error {
	// Register under the same lock as shutdown's final association sweep.
	s.amu.Lock()
	select {
	case <-s.closed:
		s.amu.Unlock()
		return net.ErrClosed
	default:
	}
	if s.started {
		s.amu.Unlock()
		return errors.New("exit: already serving")
	}
	s.started = true
	s.running.Add(1)
	s.amu.Unlock()
	defer s.running.Done()

	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, s.shutdown)
	pipe := newFECConn(s.demux.KCP(), s.demux.LossRate)
	ln, err := kcp.ServeConn(nil, 0, 0, pipe)
	defer func() {
		stop()
		cancel()
		s.shutdown()
		_ = pipe.Close()
		if ln != nil {
			_ = ln.Close()
		}
		s.workers.Wait()
	}()
	if err != nil {
		return err
	}
	s.workers.Go(func() { s.serveUDP(ctx) })
	s.workers.Go(func() { s.reapAssocs(ctx) })
	for {
		ks, err := ln.AcceptKCP()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		tuneKCP(ks)
		s.workers.Go(func() { s.serveSession(ctx, ks) })
	}
}

func (s *Server) serveSession(ctx context.Context, ks *kcp.UDPSession) {
	defer ks.Close()
	sess, err := smux.Server(ks, smuxConfig())
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	var handlers sync.WaitGroup
	defer handlers.Wait()
	defer sess.Close()
	defer cancel()
	var streams atomic.Int32
	var capLogged bool
	for {
		st, err := sess.AcceptStream()
		if err != nil {
			return
		}
		if int(streams.Load()) >= s.o.MaxStreams {
			_ = st.Close()
			if !capLogged {
				s.o.Logf("exit: session %s hit the stream cap (%d)", ks.RemoteAddr(), s.o.MaxStreams)
				capLogged = true
			}
			continue
		}
		streams.Add(1)
		handlers.Go(func() {
			defer streams.Add(-1)
			s.handleStream(ctx, st)
		})
	}
}

func (s *Server) handleStream(ctx context.Context, st *smux.Stream) {
	defer st.Close()
	_ = st.SetReadDeadline(time.Now().Add(s.o.DialTimeout))
	dest, err := ReadStreamHeader(st)
	if err != nil {
		return
	}
	_ = st.SetReadDeadline(time.Time{})
	dctx, cancel := context.WithTimeout(ctx, s.o.DialTimeout)
	defer cancel()
	target, err := s.resolveChecked(dctx, dest)
	if err != nil {
		s.o.Logf("exit: refuse %s: %v", dest, err)
		return
	}
	rc, err := s.dialer.DialContext(dctx, "tcp", target.String())
	if err != nil {
		s.o.Logf("exit: dial %s: %v", dest, err)
		return
	}
	_ = bufio.CopyConn(ctx, st, rc)
}

// resolveChecked resolves a destination on the server and applies the
// private-destination policy to the address actually dialed.
func (s *Server) resolveChecked(ctx context.Context, dest M.Socksaddr) (netip.AddrPort, error) {
	var ips []netip.Addr
	if dest.IsFqdn() {
		var err error
		ips, err = s.o.Resolver(ctx, dest.Fqdn)
		if err != nil {
			return netip.AddrPort{}, err
		}
		if len(ips) == 0 {
			return netip.AddrPort{}, errors.New("exit: no address for " + dest.Fqdn)
		}
	} else {
		ips = []netip.Addr{dest.Addr}
	}
	for _, ip := range ips {
		if !s.o.AllowPrivate && isPrivate(ip.Unmap()) {
			return netip.AddrPort{}, ErrPrivateDestination
		}
	}
	return netip.AddrPortFrom(ips[0].Unmap(), dest.Port), nil
}

func isPrivate(ip netip.Addr) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast()
}

// serveUDP reads UDP frames from every session and forwards them from a
// per-(session, assoc) socket; replies go back as frames to that session.
func (s *Server) serveUDP(ctx context.Context) {
	s.udpPipe.receiveUDP(s.useq, func(peer net.Addr, id uint16, dest M.Socksaddr) (uint64, chan udpItem) {
		a, err := s.assocFor(ctx, peer, id, s.udpPipe)
		if err != nil {
			return 0, nil
		}
		a.last.Store(time.Now().UnixNano())
		return flowID(id, peer.String(), dest.String()), a.out
	})
}

func assocKey(peer net.Addr, id uint16) string {
	return peer.String() + "/" + strconv.Itoa(int(id))
}

func (s *Server) assocFor(ctx context.Context, peer net.Addr, id uint16, udp net.PacketConn) (*assoc, error) {
	key := assocKey(peer, id)
	s.amu.Lock()
	defer s.amu.Unlock()
	select {
	case <-s.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	if !s.hasSession(peer) {
		return nil, net.ErrClosed
	}
	if a, ok := s.assocs[key]; ok {
		return a, nil
	}
	bind := ":0"
	if s.o.Bind != "" {
		bind = net.JoinHostPort(s.o.Bind, "0")
	}
	pc, err := s.lc.ListenPacket(ctx, "udp", bind)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &assoc{peer: peer, id: id, pc: pc, out: make(chan udpItem, 256), cache: map[string]netip.AddrPort{}, done: ctx.Done(), cancel: cancel}
	a.last.Store(time.Now().UnixNano())
	s.assocs[key] = a
	// reply reader: datagrams from the outbound socket back to the client
	s.workers.Go(func() {
		defer func() {
			a.stop()
			s.amu.Lock()
			if s.assocs[key] == a {
				delete(s.assocs, key)
			}
			s.amu.Unlock()
		}()
		rb := make([]byte, 65535)
		for {
			n, from, err := pc.ReadFrom(rb)
			if err != nil {
				return
			}
			saddr := M.SocksaddrFromNet(from).Unwrap()
			frame, err := EncodeUDPFrame(id, saddr, rb[:n])
			if err != nil {
				continue
			}
			a.last.Store(time.Now().UnixNano())
			// Stamp a per-flow sequence so the client reorders replies.
			seq, err := s.useq.next(flowID(id, peer.String(), saddr.String()))
			if err != nil {
				continue // drop a new reply flow while the table is full
			}
			_, _ = udp.WriteTo(prependSeq(seq, frame), peer)
		}
	})
	// sender: resolve (off the shared read loop, with a per-association cache)
	// and forward each queued datagram
	s.workers.Go(func() {
		for {
			select {
			case <-a.done:
				return
			case <-s.closed:
				return
			case it := <-a.out:
				target, err := a.target(ctx, s, it.dest)
				if err != nil {
					continue
				}
				a.last.Store(time.Now().UnixNano())
				_, _ = a.pc.WriteTo(it.payload, net.UDPAddrFromAddrPort(target))
			}
		}
	})
	return a, nil
}

// A mux session spans KCP reconnects and intervals without a live
// allocation. Raw PacketConns expose no session lifetime, so use idle expiry.
func (s *Server) hasSession(peer net.Addr) bool {
	sessions, ok := s.demux.pc.(interface{ HasSession(net.Addr) bool })
	return !ok || sessions.HasSession(peer)
}

func (s *Server) reapAssocs(ctx context.Context) {
	t := time.NewTicker(max(time.Nanosecond, min(time.Second, s.o.UDPTimeout/2)))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closed:
			return
		case now := <-t.C:
			s.amu.Lock()
			for key, a := range s.assocs {
				if now.UnixNano()-a.last.Load() > int64(s.o.UDPTimeout) || !s.hasSession(a.peer) {
					a.stop()
					delete(s.assocs, key)
				}
			}
			s.amu.Unlock()
		}
	}
}

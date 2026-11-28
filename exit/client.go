// UDP association lifetime checks informed by PavelLizunov/sing-box-vpnctl
// (GPL-3.0). See NOTICE and docs/vpnrouter-review.md.
package exit

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pion/transport/v5/deadline"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/xtaci/kcp-go/v5"
	"github.com/xtaci/smux"
)

var ErrNetwork = errors.New("exit: DialContext supports tcp only; use ListenPacket for udp")

// Limit setup work retained by a stalled smux sender, independently of the
// number of established streams. Further callers wait with their own context.
const maxPendingDials = 32

type ClientOptions struct {
	Logf func(string, ...any)
}

// Client is the proxy side of the exit protocol over one datagram pipe to
// the exit server: TCP through smux streams over a lazily established KCP
// session, UDP through framed datagrams with one association per
// ListenPacket conn.
type Client struct {
	pipe    net.PacketConn
	server  net.Addr
	demux   *Demux
	udpPipe *fecConn       // demux.UDP() wrapped in adaptive FEC (realtime flush)
	useq    *flowSequencer // per-flow send sequence for UDP reordering
	o       ClientOptions

	mu      sync.Mutex
	ks      *kcp.UDPSession
	kcpPipe *fecConn
	sess    *smux.Session
	dials   chan struct{}

	amu    sync.Mutex
	assocs map[uint16]*clientAssoc
	next   uint16

	once sync.Once
	wg   sync.WaitGroup
}

func NewClient(pipe net.PacketConn, server net.Addr, o ClientOptions) *Client {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	c := &Client{pipe: pipe, server: server, demux: NewDemux(pipe), o: o, assocs: map[uint16]*clientAssoc{}}
	// FEC-protect the UDP passthrough too (adaptive block FEC, short flush for
	// real-time), so datagram apps get the same loss recovery as the KCP path.
	c.udpPipe = newRealtimeFECConn(c.demux.UDP(), c.demux.LossRate)
	c.useq = newFlowSequencer()
	c.dials = make(chan struct{}, maxPendingDials)
	c.next = uint16(rand.Uint32())
	c.wg.Go(c.udpLoop)
	return c
}

func (c *Client) Close() error {
	c.once.Do(func() {
		// Interrupt any blocked pipe writes before waiting on KCP senders.
		_ = c.demux.Close()
		c.mu.Lock()
		if c.sess != nil {
			_ = c.sess.Close()
		}
		if c.ks != nil {
			_ = c.ks.Close()
		}
		c.ks, c.sess, c.kcpPipe = nil, nil, nil
		c.mu.Unlock()
		if c.udpPipe != nil {
			_ = c.udpPipe.Close()
		}
		// The closed demux wakes queued callers and closing smux interrupts
		// pending opens and FINs. Take every slot permanently to join setup
		// workers, including those whose callers have already returned.
		for range cap(c.dials) {
			c.dials <- struct{}{}
		}
		c.wg.Wait()
	})
	return nil
}

// session returns the live smux session, (re)establishing KCP and smux when
// there is none or the previous one died. It fails fast once the client is
// closed, instead of standing up an orphaned session that Close will never
// tear down.
func (c *Client) session(ctx context.Context) (*smux.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-c.demux.done:
		return nil, net.ErrClosed
	default:
	}
	if c.sess != nil && !c.sess.IsClosed() {
		return c.sess, nil
	}
	if c.ks != nil {
		_ = c.ks.Close()
		c.ks, c.sess = nil, nil
	}
	// Adaptive block FEC wraps the pipe; kcp-go's own FEC is off (0,0).
	pipe := newFECConn(c.demux.kcpReader(), c.demux.LossRate)
	if c.kcpPipe != nil {
		// The server still deduplicates blocks by peer across reconnects.
		// ks.Close above joined the previous FEC and KCP senders.
		pipe.nextB = c.kcpPipe.nextB
	}
	ks, err := kcp.NewConn4(rand.Uint32(), c.server, nil, 0, 0, true, pipe)
	if err != nil {
		_ = pipe.Close()
		return nil, err
	}
	tuneKCP(ks)
	sess, err := smux.Client(ks, smuxConfig())
	if err != nil {
		_ = ks.Close()
		return nil, err
	}
	c.ks, c.sess, c.kcpPipe = ks, sess, pipe
	c.o.Logf("exit: session established")
	return sess, nil
}

// DialContext opens a TCP stream and sends its destination header. Cancellation
// releases the caller immediately. smux has no per-open cancellation, so a
// stalled open or FIN can hold a setup slot until smux's own timeout or Close.
// Other streams and UDP associations keep their shared transport.
func (c *Client) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	if !strings.HasPrefix(network, "tcp") {
		return nil, ErrNetwork
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.demux.done:
		return nil, net.ErrClosed
	case c.dials <- struct{}{}:
	}

	// The worker owns the stream through the handoff. Closing take without
	// sending tells it to clean up, even if cancellation raced with success.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan struct{})
	take := make(chan bool, 1)
	defer close(take)
	var st *smux.Stream
	var err error
	go func() {
		defer func() { <-c.dials }()
		st, err = c.openStream(ctx, dest)
		close(ready)
		if claimed := <-take; !claimed && st != nil {
			_ = st.Close()
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.demux.done:
		return nil, net.ErrClosed
	case <-ready:
	}
	if canceled := ctx.Err(); canceled != nil {
		return nil, canceled
	}
	select {
	case <-c.demux.done:
		return nil, net.ErrClosed
	default:
	}
	if err != nil {
		return nil, err
	}
	take <- true
	return st, nil
}

// Return the stream even on header failure so its potentially blocking FIN
// runs in the worker after the caller has been notified.
func (c *Client) openStream(ctx context.Context, dest M.Socksaddr) (*smux.Stream, error) {
	sess, err := c.session(ctx)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, err := sess.OpenStream()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return st, err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = st.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	err = WriteStreamHeader(st, dest)
	if !stop() {
		<-interrupted
		return st, ctx.Err()
	}
	return st, err
}

// ListenPacket returns a conn bound to a fresh association id; dest is
// ignored (every WriteTo names its own destination).
func (c *Client) ListenPacket(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	c.amu.Lock()
	defer c.amu.Unlock()
	select {
	case <-c.demux.done:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	// next wraps at 16 bits. A full table would spin here holding amu,
	// preventing even an association close from freeing a slot.
	if len(c.assocs) == 1<<16 {
		return nil, errors.New("exit: no free UDP association IDs")
	}
	for {
		c.next++
		if _, taken := c.assocs[c.next]; !taken {
			break
		}
	}
	a := &clientAssoc{c: c, id: c.next, in: make(chan udpItem, 256), dl: deadline.New(), done: make(chan struct{})}
	c.assocs[a.id] = a
	return a, nil
}

func (c *Client) udpLoop() {
	c.udpPipe.receiveUDP(c.useq, func(_ net.Addr, id uint16, from M.Socksaddr) (uint64, chan udpItem) {
		c.amu.Lock()
		a := c.assocs[id]
		c.amu.Unlock()
		if a == nil {
			return 0, nil
		}
		return flowID(id, from.String()), a.in
	})
	c.amu.Lock()
	clear(c.assocs)
	c.amu.Unlock()
}

type clientAssoc struct {
	c    *Client
	id   uint16
	in   chan udpItem
	dl   *deadline.Deadline
	done chan struct{}
	once sync.Once
}

func (a *clientAssoc) ReadFrom(b []byte) (int, net.Addr, error) {
	// A queued packet must not win a select on an already closed socket.
	select {
	case <-a.done:
		return 0, nil, net.ErrClosed
	case <-a.c.demux.done:
		return 0, nil, net.ErrClosed
	default:
	}
	select {
	case p := <-a.in:
		return copy(b, p.payload), p.dest.UDPAddr(), nil
	case <-a.done:
		return 0, nil, net.ErrClosed
	case <-a.c.demux.done:
		return 0, nil, net.ErrClosed
	case <-a.dl.Done():
		return 0, nil, os.ErrDeadlineExceeded
	}
}

func (a *clientAssoc) WriteTo(b []byte, addr net.Addr) (int, error) {
	select {
	case <-a.done:
		return 0, net.ErrClosed
	case <-a.c.demux.done:
		return 0, net.ErrClosed
	default:
	}
	dest := M.SocksaddrFromNet(addr).Unwrap()
	frame, err := EncodeUDPFrame(a.id, dest, b)
	if err != nil {
		return 0, err
	}
	// Stamp a per-flow sequence so the server can reorder this conversation.
	seq, err := a.c.useq.next(flowID(a.id, dest.String()))
	if err != nil {
		return 0, err
	}
	if _, err := a.c.udpPipe.WriteTo(prependSeq(seq, frame), a.c.server); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (a *clientAssoc) Close() error {
	a.once.Do(func() {
		close(a.done)
		a.c.amu.Lock()
		delete(a.c.assocs, a.id)
		a.c.amu.Unlock()
	})
	return nil
}

func (a *clientAssoc) LocalAddr() net.Addr               { return a.c.pipe.LocalAddr() }
func (a *clientAssoc) SetDeadline(t time.Time) error     { a.dl.Set(t); return nil }
func (a *clientAssoc) SetReadDeadline(t time.Time) error { a.dl.Set(t); return nil }
func (a *clientAssoc) SetWriteDeadline(time.Time) error  { return nil }

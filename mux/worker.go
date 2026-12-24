package mux

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/romanrublev/turnrelay/credpool"
	"github.com/romanrublev/turnrelay/relay"
)

// errWriteStalled is what the write watchdog reports when a relay stopped
// taking bytes: the session is torn down so the blocked write unwinds and the
// worker reconnects, instead of sitting "active" and carrying nothing.
var errWriteStalled = errors.New("mux: relay stopped accepting writes")

// Renew on the current route. A path change moves to the next route.
var errLeaseExpired = errors.New("mux: TURN credential expired")
var errRenewed = errors.New("mux: fresh TURN credentials ready")
var errHandover = errors.New("mux: path changed, re-establishing")

type worker struct {
	id   int
	pool *Pool
}

// run keeps one allocation alive for the lifetime of ctx, restarting it
// with backoff after any failure. The backoff ladder resets once a session
// was healthy (it reached the active state, or simply outlived BackoffMax),
// so one outage does not tax every later reconnect with the maximum wait.
func (w *worker) run(ctx context.Context) {
	var backoff time.Duration
	plan := w.pool.o.TURNPlan
	count := max(1, len(plan.routes))
	index, failed := 0, 0
	for {
		start := time.Now()
		reached, err := w.once(ctx, index)
		if ctx.Err() != nil {
			return
		}
		w.pool.restarts.Add(1)
		if err == errRenewed {
			failed, backoff = 0, 0
			continue
		}
		index = (index + 1) % count
		if reached {
			failed, backoff = 0, 0
			// There are no concurrent handovers to spread for one worker.
			// Skip jitter only for a planned switch to a different route.
			if err == errLeaseExpired && count > 1 && w.pool.o.Workers == 1 {
				continue
			}
		} else {
			failed++
		}
		var delay time.Duration
		switch {
		case errors.Is(err, errHandover):
			// Spread handovers across the pool without cooling the relay.
			delay = handoverBackoff
		case count > 1 && failed < count:
			// Try unused routes promptly. Pace a flapping live connection.
			if reached {
				delay = handoverBackoff
			}
		default:
			failed = 0
			healthy := reached || time.Since(start) > w.pool.o.BackoffMax
			backoff = nextBackoff(backoff, healthy, w.pool.o.BackoffMin, w.pool.o.BackoffMax)
			delay = backoff
		}
		if err != nil && !errors.Is(err, errHandover) {
			w.pool.setErr(err)
			w.pool.o.Logf("mux: worker %d: %v; retry route %d in %v", w.id, err, index, delay)
		}
		if delay == 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(delay)):
		}
	}
}

// nextBackoff returns the delay before the next attempt given the previous
// one. A healthy session (or the very first failure, prev == 0) starts the
// ladder over at minB; otherwise the delay doubles up to maxB.
func nextBackoff(prev time.Duration, healthy bool, minB, maxB time.Duration) time.Duration {
	if healthy || prev <= 0 {
		return minB
	}
	return min(prev*2, maxB)
}

// once runs one allocation to completion. reached reports whether the
// session got as far as the active state, which run uses to reset backoff.
func (w *worker) once(ctx context.Context, index int) (reached bool, err error) {
	p := w.pool
	// A fresh attempt already uses the current path. Keep any handover
	// that arrives during setup, including just after WaitReady returns.
	select {
	case <-p.restart[w.id]:
	default:
	}
	route := TURNRoute{Creds: p.o.Creds, Transport: relay.TransportTCP}
	if p.o.TURNUDP {
		route.Transport = relay.TransportUDP
	}
	plan := p.o.TURNPlan
	if len(plan.routes) > 0 {
		route = plan.routes[index]
	}
	lease, alloc, err := w.allocate(ctx, route)
	if err != nil {
		return false, err
	}
	// evicted is set when the supervisor retires this worker's relay; the
	// cleanup then cools that relay (FailedRelay) instead of a plain Release,
	// so the next Acquire hands a different one. Any pre-active failure leaves
	// evicted false and releases normally.
	evicted := false
	defer func() {
		if evicted {
			route.Creds.FailedRelay(lease)
		} else {
			route.Creds.Release(lease)
		}
	}()
	defer alloc.Close()

	// A temporary credential bounds this allocation, never the host socket.
	if expiry := lease.Cred.ExpiresAt; !expiry.IsZero() {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, expiry)
		defer stop()
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go alloc.Keepalive(wctx, p.o.KeepaliveInterval)

	// Bound handshakes in flight: VK rate-limits bursts of new sessions.
	select {
	case p.handshakes <- struct{}{}:
	case <-ctx.Done():
		p.connecting.Add(-1)
		return false, ctx.Err()
	}
	conn, err := w.handshake(wctx, alloc.Relayed())
	<-p.handshakes
	p.connecting.Add(-1)
	if err != nil {
		return false, err
	}
	// A DTLS close alert can queue behind a blocked TURN write. Preserve
	// graceful UDP shutdown, but bound the wait even on custom sockets.
	closeConn := sync.OnceFunc(func() {
		if route.Transport == relay.TransportUDP {
			timer := time.AfterFunc(250*time.Millisecond, func() { _ = alloc.Close() })
			defer timer.Stop()
		} else {
			_ = alloc.Close()
		}
		_ = conn.Close()
	})
	stopClose := context.AfterFunc(ctx, closeConn)
	defer stopClose()
	defer closeConn()

	// Writers to this conn get a guard each, and a watchdog judges a relay that
	// stops taking bytes. Without it a blocked write wedges every writer behind
	// it (the obfs conns serialise writes and ignore write deadlines), which
	// also silences the probe loop feeding the health estimator and the zombie
	// check, so nothing else would ever notice. The watchdog closes the conn
	// itself: that is what unwedges the stuck write, including one in the hello
	// below, before the worker is even active.
	errCh := make(chan error, 4)
	var uplinkWrite, probeWrite writeGuard
	go func() {
		t := time.NewTicker(writeWatchInterval)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				errCh <- nil
				return
			case now := <-t.C:
				if d, bad := stalled(now, writeStallAfter, &uplinkWrite, &probeWrite); bad {
					p.o.Logf("mux: worker %d: relay write stuck for %v, restarting", w.id, d.Truncate(time.Millisecond))
					closeConn()
					errCh <- errWriteStalled
					return
				}
			}
		}
	}()

	probeWrite.begin(time.Now())
	_, helloErr := conn.Write(EncodeHello(p.session))
	probeWrite.end()
	if helloErr != nil {
		return false, helloErr
	}
	if p.authTag != nil {
		probeWrite.begin(time.Now())
		_, authErr := conn.Write(EncodeAuth(p.authTag))
		probeWrite.end()
		if authErr != nil {
			return false, authErr
		}
	}
	// Only evictions of the new active relay should cool this lease.
	select {
	case <-p.evict[w.id]:
	default:
	}
	reached = true
	p.active.Add(1)
	p.broadcastReady()
	defer p.active.Add(-1)
	// Fresh relay, fresh health: clear the previous session's RTT/loss so the
	// new relay is judged on its own behaviour.
	health := p.health[w.id]
	health.reset()
	health.setActive(true)
	defer health.setActive(false)
	p.o.Logf("mux: worker %d up via %s relayed %s (route %d, %s)", w.id, w.server(lease), alloc.RelayedAddr(), index, route.Transport)

	var lastInbound atomic.Int64
	lastInbound.Store(time.Now().UnixNano())

	// uplink: steal from the shared queue
	go func() {
		for {
			var pkt []byte
			var retry bool
			select {
			case <-wctx.Done():
				errCh <- nil
				return
			case pkt = <-p.up:
			case pkt = <-p.retry:
				retry = true
			}
			// Teardown raced the steal. Leave the packet for a live worker.
			if wctx.Err() != nil {
				p.requeue(pkt)
				errCh <- nil
				return
			}
			uplinkWrite.begin(time.Now())
			_, err := conn.Write(pkt)
			uplinkWrite.end()
			if err != nil {
				if !retry {
					p.requeue(pkt)
				}
				errCh <- err
				return
			}
		}
	}()

	// downlink: control frames consumed here, payload to the shared queue
	go func() {
		buf := make([]byte, maxDatagram)
		for {
			n, err := conn.Read(buf)
			if err != nil {
				// An oversize record truncates against the buffer on some
				// conns; drop it rather than tearing the worker down.
				if errors.Is(err, io.ErrShortBuffer) {
					continue
				}
				errCh <- err
				return
			}
			lastInbound.Store(time.Now().UnixNano())
			if n == 0 {
				continue
			}
			if IsControl(buf[:n]) {
				// The server echoes probes; match the echo to time this
				// worker's relay RTT and count it as a delivered probe.
				if seq, ok := ParseProbe(buf[:n]); ok {
					health.ackProbe(seq, time.Now())
				}
				continue
			}
			pkt := make([]byte, n)
			copy(pkt, buf[:n])
			select {
			case p.down <- pkt:
			case <-wctx.Done():
				errCh <- nil
				return
			}
		}
	}()

	// health probes (fast: RTT/loss per relay) and keepalive/zombie (slow:
	// hello refresh + inbound-liveness check). The server echoes probes, so
	// each probe is a round trip the downlink loop times via health.ackProbe.
	go func() {
		ht := time.NewTicker(p.o.HealthProbeInterval)
		defer ht.Stop()
		kt := time.NewTicker(p.o.ProbeInterval)
		defer kt.Stop()
		var seq uint64
		for {
			select {
			case <-wctx.Done():
				errCh <- nil
				return
			case <-ht.C:
				seq++
				now := time.Now()
				health.sentProbe(seq, now)
				health.tick(now) // sweep older unanswered probes into loss
				probeWrite.begin(now)
				_, err := conn.Write(EncodeProbe(seq))
				probeWrite.end()
				if err != nil {
					errCh <- err
					return
				}
			case <-kt.C:
				probeWrite.begin(time.Now())
				_, err := conn.Write(EncodeHello(p.session))
				probeWrite.end()
				if err != nil {
					errCh <- err
					return
				}
				if time.Since(time.Unix(0, lastInbound.Load())) > p.o.ZombieAfter {
					errCh <- errors.New("no inbound traffic, assuming zombie allocation")
					return
				}
			}
		}
	}()

	// Prepare the next credential while the current allocation still serves
	// traffic. A failed refresh leaves it running until expiry or path loss.
	var renewed <-chan struct{}
	if at := lease.Cred.RefreshAt(); !at.IsZero() {
		if pool, ok := route.Creds.(*credpool.Pool); ok {
			ready := make(chan struct{})
			renewed = ready
			var refresh sync.WaitGroup
			refresh.Go(func() {
				timer := time.NewTimer(time.Until(at))
				defer timer.Stop()
				select {
				case <-wctx.Done():
					return
				case <-timer.C:
				}
				if err := pool.Refresh(wctx, lease); err == nil {
					close(ready)
				}
			})
			defer refresh.Wait()
		}
	}

	// Only this attempt may consume its signals. In particular, decide on
	// handover before Close can wake a blocked reader or writer with an error.
	select {
	case <-renewed:
		err = errRenewed
	case err = <-errCh:
	case <-p.evict[w.id]:
		evicted = true
	case <-p.restart[w.id]:
		err = errHandover
		closeConn()
	}
	cancel()
	_ = conn.SetReadDeadline(time.Now())
	if ctx.Err() != nil {
		if expiry := lease.Cred.ExpiresAt; ctx.Err() == context.DeadlineExceeded && !expiry.IsZero() && !time.Now().Before(expiry) {
			return reached, errLeaseExpired
		}
		return reached, nil
	}
	if err == nil {
		err = net.ErrClosed
	}
	return reached, err
}

func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int64N(int64(d)))
}

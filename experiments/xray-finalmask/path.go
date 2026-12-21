package finalmask

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"time"

	"github.com/romanrublev/turnrelay"
)

// Inside the authenticated mux session. Data keeps prefix zero. Only the
// server answers requests, with an equal-size response to the same session.
const (
	pathRequest  = 1
	pathResponse = 2
	pathVersion  = 1

	pathInterval = 500 * time.Millisecond
	pathFresh    = 2 * time.Second
	pathSilence  = 4 * time.Second
	pathCooldown = 8 * time.Second
)

type pathFrame [16]byte // kind, version, 14 random bytes

func (s *serverPackets) answerProbe(p []byte, addr net.Addr) {
	if len(p) == len(pathFrame{}) && p[0] == pathRequest && p[1] == pathVersion {
		p[0] = pathResponse
		// Core's server WriteTo drops on a full downlink queue.
		_, _ = s.WriteTo(p, addr)
	}
}

type pathDialer interface {
	Stats() turnrelay.Stats
	Handover(string)
}

type pathConn struct {
	net.PacketConn
	cancel  context.CancelFunc
	done    chan struct{}
	replies chan pathFrame
}

func watchPath(parent context.Context, pc net.PacketConn, peer net.Addr, d pathDialer) *pathConn {
	ctx, cancel := context.WithCancel(parent)
	c := &pathConn{
		PacketConn: pc, cancel: cancel,
		done: make(chan struct{}), replies: make(chan pathFrame, 8),
	}
	go c.monitor(ctx, peer, d)
	return c
}

func (c *pathConn) Close() error {
	c.cancel()
	<-c.done
	return nil
}

func (c *pathConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	// The owner may close the Dialer first, leaving no active workers.
	if errors.Is(err, net.ErrClosed) {
		c.cancel()
	}
	return n, addr, err
}

func (c *pathConn) acceptReply(p []byte, _ net.Addr) {
	if len(p) == len(pathFrame{}) && p[0] == pathResponse && p[1] == pathVersion {
		select {
		case c.replies <- pathFrame(p):
		default:
		}
	}
}

func (c *pathConn) monitor(ctx context.Context, peer net.Addr, d pathDialer) {
	// At most one blocked probe. Never change the application's deadlines
	// or park the watchdog behind a full client uplink queue.
	requests := make(chan pathFrame)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for p := range requests {
			if _, err := c.WriteTo(p[:], peer); errors.Is(err, net.ErrClosed) {
				c.cancel()
				return
			}
		}
	}()
	defer func() {
		close(requests)
		_ = c.PacketConn.Close()
		<-stopped
		close(c.done)
	}()

	tick := time.NewTicker(pathInterval)
	defer tick.Stop()
	pending := make(map[pathFrame]time.Time)
	var last, retry time.Time
	var restarts int
	record := func(reply pathFrame, now time.Time) {
		if sent, ok := pending[reply]; ok && now.Sub(sent) < pathFresh {
			// Keep later requests in flight, even if the RTT spans
			// several probe intervals. Never count the same reply twice.
			for key, t := range pending {
				if !t.After(sent) {
					delete(pending, key)
				}
			}
			last = now
			// A fresh round trip ends this outage.
			retry = time.Time{}
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case reply := <-c.replies:
			record(reply, time.Now())
		case <-tick.C:
			st := d.Stats()
			now := time.Now()
			// Only a single worker's restart identifies a new active path.
			// In larger pools, failed setups on another worker also count.
			if st.Active == 0 || (st.Workers == 1 && st.Restarts != restarts) {
				restarts = st.Restarts
				last = time.Time{}
				clear(pending)
			}
			if st.Active == 0 {
				continue
			}
			// A reply may be queued when the tick wins the select or
			// while Stats runs. Check that bounded snapshot before
			// declaring silence, after invalidating old-path nonces.
			for range len(c.replies) {
				record(<-c.replies, now)
			}
			if last.IsZero() {
				last = now
			}
			if now.Sub(last) >= pathSilence && !now.Before(retry) && ctx.Err() == nil {
				clear(pending)
				retry = now.Add(pathCooldown)
				d.Handover("finalmask: no end-to-end probe replies")
				continue
			}
			for key, sent := range pending {
				if now.Sub(sent) >= pathFresh {
					delete(pending, key)
				}
			}
			p := pathFrame{pathRequest, pathVersion}
			rand.Read(p[2:])
			select {
			case requests <- p:
				p[0] = pathResponse
				pending[p] = now
			default:
			}
		}
	}
}

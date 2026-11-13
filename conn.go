package turnrelay

import (
	"context"
	"net"
	"os"
	"sync"
	"time"

	"github.com/romanrublev/turnrelay/mux"
)

// Changing a deadline wakes operations using its previous generation. They
// retry against the new generation, unless the original I/O already succeeded.
type operation struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (op *operation) reset(t time.Time) {
	if op.cancel != nil {
		op.cancel()
	}
	if t.IsZero() {
		op.ctx, op.cancel = context.WithCancel(context.Background())
	} else {
		op.ctx, op.cancel = context.WithDeadline(context.Background(), t)
	}
}

type datagramConn struct {
	d           *Dialer
	mu          sync.Mutex
	read, write operation
	closed      bool
}

func newDatagramConn(d *Dialer) *datagramConn {
	c := &datagramConn{d: d}
	c.read.reset(time.Time{})
	c.write.reset(time.Time{})
	return c
}

func (c *datagramConn) do(op *operation, fn func(context.Context) (int, error)) (int, error) {
	for {
		c.mu.Lock()
		closed, ctx := c.closed, op.ctx
		c.mu.Unlock()
		if closed {
			return 0, net.ErrClosed
		}
		// Only reset and Close can cancel an operation. Expiry is distinct.
		if ctx.Err() == context.DeadlineExceeded {
			return 0, os.ErrDeadlineExceeded
		}
		n, err := fn(ctx)
		switch err {
		case context.Canceled:
			continue
		case context.DeadlineExceeded:
			return 0, os.ErrDeadlineExceeded
		default:
			return n, err
		}
	}
}

func (c *datagramConn) Read(b []byte) (int, error) {
	return c.do(&c.read, func(ctx context.Context) (int, error) {
		p, err := c.d.pool.Read(ctx)
		return copy(b, p), err
	})
}

func (c *datagramConn) Write(b []byte) (int, error) {
	return c.do(&c.write, func(ctx context.Context) (int, error) {
		if mux.IsControl(b) {
			return 0, mux.ErrReservedFrame
		}
		if err := c.d.pool.Write(ctx, b); err != nil {
			return 0, err
		}
		return len(b), nil
	})
}

func (c *datagramConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		c.read.cancel()
		c.write.cancel()
		c.d.mu.Lock()
		c.d.inUse = false
		c.d.mu.Unlock()
	}
	return nil
}

func (c *datagramConn) LocalAddr() net.Addr                { return &net.UDPAddr{IP: net.IPv4zero} }
func (c *datagramConn) RemoteAddr() net.Addr               { return c.d.ServerAddr() }
func (c *datagramConn) SetDeadline(t time.Time) error      { return c.deadline(t, true, true) }
func (c *datagramConn) SetReadDeadline(t time.Time) error  { return c.deadline(t, true, false) }
func (c *datagramConn) SetWriteDeadline(t time.Time) error { return c.deadline(t, false, true) }
func (c *datagramConn) deadline(t time.Time, r, w bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	if r {
		c.read.reset(t)
	}
	if w {
		c.write.reset(t)
	}
	return nil
}

type packetConn struct {
	*datagramConn
	owned bool
}

func (p *packetConn) Close() error {
	_ = p.datagramConn.Close()
	if p.owned {
		return p.d.Close()
	}
	return nil
}
func (p *packetConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, err := p.Read(b)
	if err != nil {
		return 0, nil, err
	}
	return n, p.RemoteAddr(), nil
}
func (p *packetConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	a, ok := addr.(*net.UDPAddr)
	if !ok || a == nil || a.Port < 1 || a.Port > 65535 || !a.IP.Equal(p.d.peer.IP) || a.Port != p.d.peer.Port || a.Zone != p.d.peer.Zone {
		return 0, ErrPeer
	}
	return p.Write(b)
}

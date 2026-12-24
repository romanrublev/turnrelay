package mux

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/romanrublev/turnrelay/credpool"
	"github.com/romanrublev/turnrelay/relay"
)

// TURNRoute binds a transport and TLS identity to its own credential source.
type TURNRoute struct {
	Creds     Acquirer
	Transport relay.Transport
	TLS       *relay.TLSOptions
}

// TURNPlan is an immutable ordered set of routes. Its zero value uses
// Options.Creds, TURNUDP and TURNOverride for backwards compatibility.
type TURNPlan struct {
	routes  []TURNRoute
	timeout time.Duration
}

// NewTURNPlan snapshots the route settings. A worker can wrap around to
// route zero, so a mixed plan always needs explicit downgrade permission.
func NewTURNPlan(routes []TURNRoute, timeout time.Duration, allowInsecureFallback bool) (TURNPlan, error) {
	if len(routes) == 0 || timeout < 0 {
		return TURNPlan{}, errors.New("mux: expected TURN routes and a nonnegative connect timeout")
	}
	if timeout == 0 && len(routes) > 1 {
		timeout = 5 * time.Second
	}
	plan := TURNPlan{routes: append([]TURNRoute(nil), routes...), timeout: timeout}
	var secure, plain bool
	for i := range plan.routes {
		r := &plan.routes[i]
		if r.Creds == nil {
			return TURNPlan{}, errors.New("mux: missing TURN credential source")
		}
		switch r.Transport {
		case relay.TransportTLS:
			secure = true
			if r.TLS != nil {
				opts := *r.TLS
				if opts.RootCAs != nil {
					opts.RootCAs = opts.RootCAs.Clone()
				}
				r.TLS = &opts
			}
		case relay.TransportTCP, relay.TransportUDP:
			plain = true
			if r.TLS != nil {
				return TURNPlan{}, errors.New("mux: TLS options require TURN over TLS")
			}
		default:
			return TURNPlan{}, errors.New("mux: expected TURN transport udp, tcp or tls")
		}
	}
	if secure && plain && !allowInsecureFallback {
		return TURNPlan{}, errors.New("mux: mixing TLS and plaintext TURN requires AllowInsecureFallback")
	}
	return plan, nil
}

func (w *worker) server(lease *credpool.Lease) string {
	o := &w.pool.o
	if len(o.TURNPlan.routes) == 0 && o.TURNOverride != "" {
		return o.TURNOverride
	}
	return lease.Cred.Relay(lease.Index)
}

// End the allocation deadline before waiting for a handshake slot.
func (w *worker) allocate(ctx context.Context, route TURNRoute) (*credpool.Lease, *relay.Allocation, error) {
	p := w.pool
	if timeout := p.o.TURNPlan.timeout; timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	lease, err := route.Creds.Acquire(ctx, w.id)
	if err != nil {
		return nil, nil, err
	}
	// Do not send a secure TURN URI's credentials over a plaintext route.
	if required := lease.Cred.RequiredTransport; required != "" && required != string(route.Transport) {
		route.Creds.Release(lease)
		return nil, nil, errors.New("mux: credential requires a different TURN transport")
	}
	if expiry := lease.Cred.ExpiresAt; !expiry.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, expiry)
		defer cancel()
	}
	p.connecting.Add(1)
	alloc, err := relay.Allocate(ctx, relay.Options{
		Transport: route.Transport, TLS: route.TLS,
		Server: w.server(lease), Username: lease.Cred.Username, Password: lease.Cred.Password,
		PeerIsIPv6: p.o.Peer.IP.To4() == nil, DialContext: p.o.DialContext,
	})
	if err != nil {
		p.connecting.Add(-1)
		route.Creds.Failed(lease, err)
		return nil, nil, err
	}
	return lease, alloc, nil
}

// Start a separate budget once the worker owns a handshake slot. Canceling
// DTLS alone cannot interrupt a TURN CreatePermission blocked in a socket write.
func (w *worker) handshake(ctx context.Context, underlay net.PacketConn) (net.Conn, error) {
	o := &w.pool.o
	timeout := o.TURNPlan.timeout
	if timeout == 0 {
		timeout = 20 * time.Second // match the default obfs handshake timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = underlay.Close() })
	conn, err := o.Wrapper.Client(ctx, underlay, o.Peer)
	stop() // detach before canceling a successful handshake's context
	if ctx.Err() != nil {
		// If success raced expiry, retire the allocation before the DTLS alert.
		_ = underlay.Close()
		if conn != nil {
			_ = conn.Close()
		}
		return nil, fmt.Errorf("mux: exit handshake: %w", ctx.Err())
	}
	return conn, err
}

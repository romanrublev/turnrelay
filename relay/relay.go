// Package relay opens one TURN allocation and keeps it alive.
package relay

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/logging"
	"github.com/pion/stun/v4"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/turn/v5"
)

// Transport selects the client-to-TURN leg. The relayed socket stays UDP.
type Transport string

const (
	TransportUDP Transport = "udp"
	TransportTCP Transport = "tcp"
	TransportTLS Transport = "tls"
)

// TLSOptions customizes certificate verification for TransportTLS.
type TLSOptions struct {
	ServerName string         // defaults to the original host in Options.Server
	RootCAs    *x509.CertPool // nil uses system roots
}

type Options struct {
	Server     string // host:port of the TURN relay
	Username   string
	Password   string
	UDP        bool // legacy selection when Transport is empty: true for UDP, false for TCP
	Transport  Transport
	TLS        *TLSOptions // optional, only valid with TransportTLS
	PeerIsIPv6 bool        // request an IPv6 relayed address
	Logger     logging.LoggerFactory
	// DialContext opens the socket towards the relay. nil uses the net
	// package directly. It is called once per allocation with network "udp"
	// (or "tcp" for TCP and TLS) and the resolved relay host:port; a UDP
	// conn must be connected to that address, since it is driven as a
	// PacketConn whose every write goes to the relay. Socket buffers are
	// enlarged only when the returned conn is a *net.UDPConn. This is the
	// hook a sing-box outbound uses for detour and bind_interface.
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
}

type Allocation struct {
	client  *turn.Client
	relayed net.PacketConn
}

// A wrapper may close the relayed socket before its owner closes the
// allocation. Give both paths the same bounded shutdown.
type managedRelay struct {
	net.PacketConn
	close func() error
}

func (r *managedRelay) Close() error { return r.close() }

// connectedUDP makes a connected UDP socket usable as net.PacketConn.
type connectedUDP struct{ *net.UDPConn }

func (c *connectedUDP) WriteTo(b []byte, _ net.Addr) (int, error) { return c.Write(b) }

// connectedConn does the same for any connected datagram net.Conn that a
// custom DialContext returns: reads are attributed to the relay, writes
// ignore the destination.
type connectedConn struct {
	net.Conn
	peer net.Addr
}

func (c *connectedConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, err := c.Conn.Read(b)
	return n, c.peer, err
}

func (c *connectedConn) WriteTo(b []byte, _ net.Addr) (int, error) { return c.Conn.Write(b) }

// dialUDP opens the connected UDP socket to raddr, through o.DialContext
// when set.
func dialUDP(ctx context.Context, o Options, raddr *net.UDPAddr) (net.PacketConn, io.Closer, error) {
	if o.DialContext == nil {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "udp", raddr.String())
		if err != nil {
			return nil, nil, err
		}
		c := conn.(*net.UDPConn)
		setBuffers(c)
		return &connectedUDP{c}, c, nil
	}
	c, err := o.DialContext(ctx, "udp", raddr.String())
	if err != nil {
		return nil, nil, err
	}
	if uc, ok := c.(*net.UDPConn); ok {
		setBuffers(uc)
		return &connectedUDP{uc}, uc, nil
	}
	return &connectedConn{Conn: c, peer: raddr}, c, nil
}

func dialTCP(ctx context.Context, o Options, address string) (net.Conn, error) {
	if o.DialContext == nil {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", address)
	}
	return o.DialContext(ctx, "tcp", address)
}

func setBuffers(c *net.UDPConn) {
	_ = c.SetReadBuffer(640 * 1024)
	_ = c.SetWriteBuffer(640 * 1024)
}

func resolve(ctx context.Context, host, port string) (*net.UDPAddr, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if host == "" || err != nil || n == 0 {
		return nil, errors.New("invalid TURN endpoint")
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, errors.New("empty TURN address list")
	}
	// Preserve ResolveUDPAddr's IPv4 preference for dual-stack names.
	ip := ips[0].Unmap()
	for _, addr := range ips {
		if addr.Unmap().Is4() {
			ip = addr.Unmap()
			break
		}
	}
	if ip.IsUnspecified() || ip.IsMulticast() {
		return nil, errors.New("invalid TURN address")
	}
	return net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, uint16(n))), nil
}

func (o Options) transportConfig(host string) (Transport, *tls.Config, error) {
	transport := o.Transport
	if transport == "" {
		transport = TransportTCP
		if o.UDP {
			transport = TransportUDP
		}
	}
	var tlsConfig *tls.Config
	switch transport {
	case TransportUDP, TransportTCP:
		if o.TLS != nil {
			return "", nil, errors.New("relay: TLS options require TLS transport")
		}
	case TransportTLS:
		var opts TLSOptions
		if o.TLS != nil {
			opts = *o.TLS
		}
		tlsConfig = &tls.Config{ServerName: cmp.Or(opts.ServerName, host), RootCAs: opts.RootCAs}
	default:
		return "", nil, fmt.Errorf("relay: unknown transport %q", transport)
	}
	return transport, tlsConfig, nil
}

func Allocate(ctx context.Context, o Options) (*Allocation, error) {
	host, port, err := net.SplitHostPort(o.Server)
	if err != nil {
		return nil, fmt.Errorf("relay: resolve %s: %w", o.Server, err)
	}
	transport, tlsConfig, err := o.transportConfig(host)
	if err != nil {
		return nil, err
	}
	if o.Logger == nil {
		f := logging.NewDefaultLoggerFactory()
		f.DefaultLogLevel = logging.LogLevelWarn
		o.Logger = f
	}
	raddr, err := resolve(ctx, host, port)
	if err != nil {
		return nil, fmt.Errorf("relay: resolve %s: %w", o.Server, err)
	}
	var (
		turnConn net.PacketConn
		release  *releaseSocket
		base     io.Closer
	)
	if transport == TransportUDP {
		turnConn, base, err = dialUDP(ctx, o, raddr)
		if err != nil {
			return nil, fmt.Errorf("relay: dial udp: %w", err)
		}
		release = &releaseSocket{PacketConn: turnConn, done: make(chan struct{}, 1)}
		turnConn = release
	} else {
		c, err := dialTCP(ctx, o, raddr.String())
		if err != nil {
			return nil, fmt.Errorf("relay: dial tcp: %w", err)
		}
		base = c
		if tlsConfig != nil {
			secure := tls.Client(c, tlsConfig)
			if err := secure.HandshakeContext(ctx); err != nil {
				_ = c.Close()
				return nil, fmt.Errorf("relay: TLS handshake: %w", err)
			}
			c = secure
		}
		turnConn = turn.NewSTUNConn(c)
	}
	family := turn.RequestedAddressFamilyIPv4
	if o.PeerIsIPv6 {
		family = turn.RequestedAddressFamilyIPv6
	}
	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr:         raddr.String(),
		TURNServerAddr:         raddr.String(),
		Conn:                   turnConn,
		Net:                    new(stdnet.Net), // zero value: no interface enumeration (Huawei ROMs deny NETLINK)
		Username:               o.Username,
		Password:               o.Password,
		RequestedAddressFamily: family,
		LoggerFactory:          o.Logger,
	})
	if err != nil {
		_ = base.Close()
		return nil, fmt.Errorf("relay: client: %w", err)
	}
	if err := client.Listen(); err != nil {
		client.Close()
		_ = base.Close()
		return nil, fmt.Errorf("relay: listen: %w", err)
	}
	// Pion waits for responses with ctx but a blocking WriteTo needs a
	// socket close. Detach cancellation before handing off the allocation.
	closeSocket := sync.OnceFunc(func() { _ = base.Close() })
	stop := context.AfterFunc(ctx, closeSocket)
	relayed, err := client.AllocateWithContext(ctx)
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		closeSocket()
		if relayed != nil {
			_ = relayed.Close()
		}
		client.Close()
		return nil, fmt.Errorf("relay: allocate: %w", err)
	}
	closeAllocation := sync.OnceValue(func() error {
		// Pion writes a final TURN Refresh and TLS sends close_notify.
		// Give both a chance, then interrupt even a blocked socket write.
		expired := make(chan struct{})
		timer := time.AfterFunc(250*time.Millisecond, func() { close(expired); closeSocket() })
		defer timer.Stop()
		if release != nil {
			release.closing.Store(true)
		}
		err := relayed.Close()
		if err == nil && release != nil && release.request.Load() != nil {
			select {
			case <-release.done:
			case <-expired:
			}
		}
		client.Close()
		if tlsConfig != nil {
			_ = turnConn.Close()
		} else {
			closeSocket()
		}
		return err
	})
	return &Allocation{client: client, relayed: &managedRelay{relayed, closeAllocation}}, nil
}

func (a *Allocation) Relayed() net.PacketConn { return a.relayed }
func (a *Allocation) RelayedAddr() net.Addr   { return a.relayed.LocalAddr() }

func (a *Allocation) Close() error { return a.relayed.Close() }

// Keepalive sends STUN Binding requests until ctx ends; VK relays drop
// silent allocations well before the 10 minute lifetime.
func (a *Allocation) Keepalive(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = a.client.SendBindingRequest()
		}
	}
}

// turnCode extracts the STUN/TURN numeric error code from err, if err (or
// something it wraps) is a *stun.TurnError. turn.Client's AllocateWithContext
// returns this type directly for any TURN error response (see pion/turn v5.1.1
// client.go's sendAllocateRequest), and Allocate's fmt.Errorf("...: %w", err)
// wrapping keeps it reachable via errors.As.
func turnCode(err error) (int, bool) {
	var te *stun.TurnError
	if errors.As(err, &te) {
		return int(te.ErrorCodeAttr.Code), true
	}
	return 0, false
}

func IsQuotaError(err error) bool {
	if err == nil {
		return false
	}
	if c, ok := turnCode(err); ok {
		return c == 486
	}
	return strings.Contains(strings.ToLower(err.Error()), "quota")
}

func IsAuthError(err error) bool {
	if err == nil {
		return false
	}
	if c, ok := turnCode(err); ok {
		// 400 is only accepted here as a *typed* TURN error code: pion/turn
		// v5.1.1's server answers a rejected custom AuthHandler (wrong
		// username, or a message-integrity/password mismatch) with a bare
		// 400 rather than the RFC 5389 401; coturn and VK's relays answer
		// 401. Requiring the typed code (rather than a bare "400" substring
		// match against err.Error()) keeps this from misclassifying
		// unrelated failures whose message happens to contain "400", such
		// as a dial error against a host:port ending in 400.
		return c == 401 || c == 438 || c == 400
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unauthorized") || strings.Contains(s, "stale nonce") ||
		strings.Contains(s, "invalid credential")
}

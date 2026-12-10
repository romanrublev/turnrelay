package turnrelay

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/romanrublev/turnrelay/credpool"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/provider"
	"github.com/romanrublev/turnrelay/provider/static"
)

type Mode = obfs.Mode

const (
	ModeSRTP = obfs.ModeSRTP
	ModeWrap = obfs.ModeWrap
	ModeDTLS = obfs.ModeDTLS

	MaxPayload         = mux.MaxPayload
	DefaultConnections = 1
	MaxConnections     = 60
)

const ProviderStatic = "static"

var (
	ErrTCPUnsupported = errors.New("turnrelay: fixed peer transport requires UDP")
	ErrPeer           = errors.New("turnrelay: destination does not match the configured peer")
	ErrInUse          = errors.New("turnrelay: session already has a reader")
)

type Config struct {
	Provider     string // empty or "static". Use Fetcher for a custom credential source.
	TURNServer   string // relay host:port
	TURNUsername string // static
	TURNPassword string // static
	Server       netip.AddrPort
	Connections  int
	Mode         Mode
	Password     string
	WrapKey      []byte
	// ServerFingerprint, when set, is the SHA-256 of the exit server's DTLS
	// certificate. The client pins it, authenticating the server against an
	// on-path MITM (the TURN relay or a network attacker). Empty keeps the
	// legacy unauthenticated DTLS. See obfs.Options.ServerFingerprint.
	ServerFingerprint []byte
	TURNUDP           *bool // nil means true
	Logf              func(string, ...any)
	// DialContext opens connected sockets to the TURN relay.
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
	// Fetcher supplies authorized credentials for each source ID instead of static credentials.
	Sources []string
	Fetcher provider.Fetcher
}

type Stats struct {
	Workers, Active, Connecting, Restarts int
	CredSlots                             int
	RefreshPausedUntil                    time.Time
	LastError                             string
}

type Dialer struct {
	workers int
	creds   *credpool.Pool
	pool    *mux.Pool
	peer    *net.UDPAddr

	mu                     sync.Mutex
	started, closed, inUse bool
	stop                   func() bool
}

// UDPAddr.AddrPort can represent IPv4 as ::ffff:a.b.c.d. Match the family
// used by TURN and by WriteTo, without silently dropping a supplied zone.
func canonicalPeer(ap netip.AddrPort) (netip.AddrPort, bool) {
	addr := ap.Addr()
	if addr.Is4In6() && addr.Zone() != "" {
		return netip.AddrPort{}, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || ap.Port() == 0 || addr.WithZone("").IsUnspecified() || addr.IsMulticast() {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr, ap.Port()), true
}

func New(cfg Config) (*Dialer, error) {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.Provider != "" && cfg.Provider != ProviderStatic {
		return nil, fmt.Errorf("turnrelay: unsupported provider %q", cfg.Provider)
	}
	links := append([]string(nil), cfg.Sources...)
	fetcher := cfg.Fetcher
	if fetcher == nil {
		if len(links) != 0 || cfg.TURNUsername == "" || cfg.TURNPassword == "" {
			return nil, errors.New("turnrelay: provide static TURN credentials or a Fetcher")
		}
		host, port, err := net.SplitHostPort(cfg.TURNServer)
		n, parseErr := strconv.ParseUint(port, 10, 16)
		if err != nil || host == "" || parseErr != nil || n == 0 {
			return nil, errors.New("turnrelay: expected TURN host and nonzero port")
		}
		links = []string{"static"}
		fetcher = static.New(cfg.TURNServer, cfg.TURNUsername, cfg.TURNPassword)
	} else {
		if cfg.TURNServer != "" || cfg.TURNUsername != "" || cfg.TURNPassword != "" || cfg.Provider != "" {
			return nil, errors.New("turnrelay: cannot mix static credentials and Fetcher")
		}
		if len(links) == 0 {
			links = []string{"default"}
		}
		for _, id := range links {
			if id == "" {
				return nil, errors.New("turnrelay: empty credential source")
			}
		}
	}
	if len(cfg.ServerFingerprint) != 0 && len(cfg.ServerFingerprint) != 32 {
		return nil, errors.New("turnrelay: expected SHA-256 certificate fingerprint")
	}
	cfg.ServerFingerprint = append([]byte(nil), cfg.ServerFingerprint...)
	cfg.WrapKey = append([]byte(nil), cfg.WrapKey...)
	peer, ok := canonicalPeer(cfg.Server)
	if !ok {
		return nil, errors.New("turnrelay: server address is required")
	}
	if cfg.Connections == 0 {
		cfg.Connections = DefaultConnections
	}
	if cfg.Connections < 1 || cfg.Connections > MaxConnections {
		return nil, fmt.Errorf("turnrelay: connections must be 1..%d", MaxConnections)
	}
	if cfg.Mode == "" {
		cfg.Mode = ModeSRTP
	}
	wrapper, err := obfs.New(cfg.Mode, obfs.Options{Password: cfg.Password, WrapKey: cfg.WrapKey, ServerFingerprint: cfg.ServerFingerprint})
	if err != nil {
		return nil, fmt.Errorf("turnrelay: %w", err)
	}
	udp := true
	if cfg.TURNUDP != nil {
		udp = *cfg.TURNUDP
	}
	d := &Dialer{workers: cfg.Connections, peer: net.UDPAddrFromAddrPort(peer)}
	d.creds = credpool.New(fetcher, credpool.Options{Links: links, Logf: cfg.Logf, TTL: 8 * time.Hour, Margin: 30 * time.Minute})
	d.pool = mux.New(mux.Options{
		Workers: cfg.Connections, Peer: d.peer, Wrapper: wrapper, Creds: d.creds,
		TURNUDP: udp, Logf: cfg.Logf, DialContext: cfg.DialContext,
		Password: cfg.Password,
	})
	return d, nil
}

func (d *Dialer) Start(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return net.ErrClosed
	}
	if d.started {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.pool.Start(ctx)
	d.started = true
	d.stop = context.AfterFunc(ctx, func() { _ = d.Close() })
	return nil
}

// Handover tells the worker pool that the path under it changed (a different
// Wi-Fi, a switch to mobile data, a machine that woke from sleep): every TURN
// allocation is bound to the old source address and is dead. Without this the
// pool waits for its zombie timeout to notice minutes later; with it the
// sessions are rebuilt in seconds. Safe to call often - a handover already in
// flight is not repeated.
func (d *Dialer) Handover(reason string) {
	d.mu.Lock()
	active := d.started && !d.closed
	d.mu.Unlock()
	if active {
		d.pool.Handover(reason)
	}
}

func (d *Dialer) Close() error {
	d.mu.Lock()
	d.closed = true
	if d.stop != nil {
		d.stop()
	}
	d.mu.Unlock()
	d.pool.Close()
	return nil
}

func (d *Dialer) ServerAddr() *net.UDPAddr { return net.UDPAddrFromAddrPort(d.peer.AddrPort()) }

func (d *Dialer) WaitReady(ctx context.Context, n int) error {
	if n < 1 || n > d.workers {
		return errors.New("turnrelay: invalid ready count")
	}
	return d.pool.WaitReady(ctx, n)
}

// DialContext acquires the only active view of this fixed-peer datagram session.
// Closing the view releases it. Queued packets belong to the session, so use a
// separate Dialer for each independent conversation.
func (d *Dialer) DialContext(ctx context.Context, network string, dest netip.AddrPort) (net.Conn, error) {
	if network != "udp" && network != "udp4" && network != "udp6" {
		return nil, ErrTCPUnsupported
	}
	if (network == "udp4" && !d.peer.AddrPort().Addr().Is4()) || (network == "udp6" && !d.peer.AddrPort().Addr().Is6()) {
		return nil, ErrPeer
	}
	c, err := d.acquire(ctx, dest)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (d *Dialer) acquire(ctx context.Context, dest netip.AddrPort) (*datagramConn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dest != (netip.AddrPort{}) {
		if peer, ok := canonicalPeer(dest); !ok || peer != d.peer.AddrPort() {
			return nil, ErrPeer
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, net.ErrClosed
	}
	if !d.started {
		return nil, errors.New("turnrelay: call Start first")
	}
	if d.inUse {
		return nil, ErrInUse
	}
	d.inUse = true
	return newDatagramConn(d), nil
}

// ListenPacket accepts the configured peer or a zero address. WriteTo must name the peer.
func (d *Dialer) ListenPacket(ctx context.Context, dest netip.AddrPort) (net.PacketConn, error) {
	c, err := d.acquire(ctx, dest)
	if err != nil {
		return nil, err
	}
	return &packetConn{datagramConn: c}, nil
}

// OpenPacket starts an independent session and waits for one active worker.
// Canceling ctx or closing the returned pipe releases the entire pool.
func OpenPacket(ctx context.Context, cfg Config) (net.PacketConn, error) {
	d, err := New(cfg)
	if err != nil {
		return nil, err
	}
	if err = d.Start(ctx); err == nil {
		err = d.WaitReady(ctx, 1)
	}
	if err == nil {
		var c *datagramConn
		c, err = d.acquire(ctx, cfg.Server)
		if err == nil {
			return &packetConn{datagramConn: c, owned: true}, nil
		}
	}
	_ = d.Close()
	return nil, err
}

func (d *Dialer) Stats() Stats {
	ps, cs := d.pool.Stats(), d.creds.Stats()
	st := Stats{Workers: d.workers, Active: ps.Active, Connecting: ps.Connecting, Restarts: ps.Restarts,
		CredSlots: cs.Slots, RefreshPausedUntil: cs.RefreshPausedUntil, LastError: ps.LastError}
	if st.LastError == "" {
		st.LastError = cs.LastError
	}
	return st
}

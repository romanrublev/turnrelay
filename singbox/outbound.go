// Lifecycle and connected UDP support informed by PavelLizunov/sing-box-vpnctl
// (GPL-3.0). See NOTICE and docs/vpnrouter-review.md.
package singbox

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/exit"
	"github.com/romanrublev/turnrelay/provider"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	tun "github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/common/x/list"
	"github.com/sagernet/sing/service"
)

var (
	_ adapter.Outbound  = (*Outbound)(nil)
	_ adapter.Lifecycle = (*Outbound)(nil)
)

// Outbound is a sing-box outbound that wraps the core turnrelay.Dialer. In
// the default (wireguard) server type it presents N TURN allocations as one
// UDP-only datagram pipe, used as the wireguard endpoint's detour. In exit
// server type it is a normal TCP+UDP proxy outbound backed by an exit.Client
// over that same datagram pipe, with no WireGuard involved.
type Outbound struct {
	outbound.Adapter
	ctx    context.Context
	logger log.ContextLogger
	dialer *turnrelay.Dialer
	exit   bool
	mu     sync.Mutex
	client *exit.Client // exit mode only, created in Start

	// Serialize startup and cleanup independently of interface callbacks.
	lifecycleMu     sync.Mutex
	started, closed bool

	// Default-interface subscription: the signal that the path changed.
	monitor   tun.DefaultInterfaceMonitor
	ifaceCB   *list.Element[tun.DefaultInterfaceUpdateCallback]
	lastIface string // name of the default interface last seen, for dedupe
}

// NewOutbound builds the outbound from its JSON options. The credential pool
// is created here but only started in Start.
func NewOutbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options TurnrelayOutboundOptions) (adapter.Outbound, error) {
	return newOutbound(ctx, logger, tag, options, nil)
}

func newOutbound(ctx context.Context, logger log.ContextLogger, tag string, options TurnrelayOutboundOptions, fetch provider.Fetcher) (adapter.Outbound, error) {
	serverType := options.ServerType
	if serverType == "" {
		serverType = ServerTypeWireGuard
	}
	var isExit bool
	switch serverType {
	case ServerTypeWireGuard:
	case ServerTypeExit:
		if options.Password == "" {
			return nil, E.New("turnrelay: server_type exit requires a password")
		}
		isExit = true
	default:
		return nil, E.New("turnrelay: unknown server_type ", serverType)
	}
	host := options.Provider == "host"
	if host {
		if fetch == nil || tag == "" {
			return nil, E.New("turnrelay: host provider requires a registered fetcher and outbound tag")
		}
		options.Provider = ""
	}
	cfg, err := options.toConfig()
	if err != nil {
		return nil, err
	}
	if host {
		cfg.Sources = []string{tag}
		cfg.Fetcher = fetch
	}
	hook, err := dialHook(ctx, options.DialerOptions)
	if err != nil {
		return nil, err
	}
	cfg.DialContext = hook
	if logger != nil {
		cfg.Logf = func(format string, args ...any) { logger.Debug(fmt.Sprintf(format, args...)) }
	}
	d, err := turnrelay.New(cfg)
	if err != nil {
		return nil, err
	}
	networks := []string{N.NetworkUDP}
	if isExit {
		networks = []string{N.NetworkTCP, N.NetworkUDP}
	}
	return &Outbound{
		Adapter: outbound.NewAdapterWithDialerOptions(TypeTurnrelay, tag, networks, options.DialerOptions),
		ctx:     ctx,
		logger:  logger,
		dialer:  d,
		exit:    isExit,
	}, nil
}

// dialHook wires the core library's socket dialer to sing-box's, so that every
// socket the library opens (the TURN relays) goes through
// sing-box's dialer. This is what makes route.auto_detect_interface (and any
// detour / bind_interface) apply to those sockets, so they bind to the physical
// interface and bypass sing-box's own tun instead of looping back into it.
//
// It is built whenever a network manager is present in the context, i.e. when
// running under a real box. dialer.New reads runtime managers from the context
// and cannot run without them, so a bare unit test context (no network manager)
// gets a nil hook and the core library dials directly.
func dialHook(ctx context.Context, options option.DialerOptions) (func(context.Context, string, string) (net.Conn, error), error) {
	if service.FromContext[adapter.NetworkManager](ctx) == nil {
		return nil, nil
	}
	sbDialer, err := dialer.New(ctx, options, true)
	if err != nil {
		return nil, err
	}
	return func(c context.Context, network, address string) (net.Conn, error) {
		return sbDialer.DialContext(c, network, M.ParseSocksaddr(address))
	}, nil
}

// Start starts the credential and worker pools once the box reaches the start
// stage. The wireguard endpoint depends on this outbound (via detour), so
// sing-box starts it first and the pool is filling before the endpoint binds.
// In exit mode it also opens the datagram pipe to the exit server and wraps
// it in an exit.Client.
func (o *Outbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage != adapter.StartStateStart {
		return nil
	}
	o.lifecycleMu.Lock()
	defer o.lifecycleMu.Unlock()
	if o.closed {
		return net.ErrClosed
	}
	if o.started {
		return nil
	}
	ctx := scope.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	// The scope owns teardown, including a failed start in a later component.
	scope.Add(o.Close)
	if err := o.dialer.Start(ctx); err != nil {
		return err
	}
	o.started = true
	o.watchDefaultInterface()
	if !o.exit {
		return nil
	}
	pc, err := o.dialer.ListenPacket(ctx, netip.AddrPort{})
	if err != nil {
		return err
	}
	logf := func(string, ...any) {}
	if o.logger != nil {
		logf = func(format string, args ...any) { o.logger.Debug(fmt.Sprintf(format, args...)) }
	}
	o.mu.Lock()
	o.client = exit.NewClient(pc, o.dialer.ServerAddr(), exit.ClientOptions{Logf: logf})
	o.mu.Unlock()
	return nil
}

// watchDefaultInterface asks the box to tell us when the default route moves
// (Wi-Fi to mobile data, a cable pulled, a wake onto a different network) and
// hands that to the pool as a handover. The first callback only seeds the
// current interface, and a callback naming the same interface is ignored:
// sing-box also fires this while bringing its own tun up.
func (o *Outbound) watchDefaultInterface() {
	nm := service.FromContext[adapter.NetworkManager](o.ctx)
	if nm == nil {
		return
	}
	mon := nm.InterfaceMonitor()
	if mon == nil {
		return
	}
	o.mu.Lock()
	if iface := mon.DefaultInterface(); iface != nil {
		o.lastIface = iface.Name
	}
	o.mu.Unlock()
	o.monitor = mon
	o.ifaceCB = mon.RegisterCallback(func(iface *control.Interface, _ int) {
		name := ""
		if iface != nil {
			name = iface.Name
		}
		o.mu.Lock()
		changed := name != o.lastIface
		o.lastIface = name
		o.mu.Unlock()
		if !changed {
			return
		}
		if o.logger != nil {
			o.logger.Info("turnrelay: default interface is now ", name, ", re-establishing the relay pool")
		}
		o.dialer.Handover("default interface is now " + name)
	})
}

func (o *Outbound) Close() error {
	o.lifecycleMu.Lock()
	defer o.lifecycleMu.Unlock()
	if o.closed {
		return nil
	}
	o.closed = true
	if o.monitor != nil && o.ifaceCB != nil {
		o.monitor.UnregisterCallback(o.ifaceCB)
		o.ifaceCB = nil
	}
	o.mu.Lock()
	c := o.client
	o.client = nil
	o.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	return o.dialer.Close()
}

func (o *Outbound) exitClient() (*exit.Client, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.client == nil {
		return nil, E.New("turnrelay: outbound not started")
	}
	return o.client, nil
}

func (o *Outbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if !o.exit {
		if !destination.IsIP() {
			return nil, turnrelay.ErrPeer
		}
		return o.dialer.DialContext(ctx, network, destination.AddrPort())
	}
	c, err := o.exitClient()
	if err != nil {
		return nil, err
	}
	if N.NetworkName(network) == N.NetworkUDP {
		if !destination.IsIP() || destination.Addr.IsUnspecified() || destination.Port == 0 {
			return nil, E.New("turnrelay: connected UDP needs a peer IP and port")
		}
		pc, err := c.ListenPacket(ctx, destination)
		if err != nil {
			return nil, err
		}
		return &udpConn{PacketConn: pc, peer: destination.UDPAddr()}, nil
	}
	return c.DialContext(ctx, network, destination)
}

// sing-box may ask for a connected UDP socket instead of a PacketConn.
// Keep replies from unrelated senders out of the connected stream.
type udpConn struct {
	net.PacketConn
	peer *net.UDPAddr
}

func (u *udpConn) RemoteAddr() net.Addr { return u.peer }

func (u *udpConn) Write(p []byte) (int, error) { return u.WriteTo(p, u.peer) }

func (u *udpConn) Read(p []byte) (int, error) {
	for {
		n, addr, err := u.ReadFrom(p)
		if err != nil {
			return 0, err
		}
		if src, ok := addr.(*net.UDPAddr); ok && src.Port == u.peer.Port && src.IP.Equal(u.peer.IP) {
			return n, nil
		}
	}
}

func (o *Outbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	if !o.exit {
		if destination.IsFqdn() {
			return nil, turnrelay.ErrPeer
		}
		return o.dialer.ListenPacket(ctx, destination.AddrPort())
	}
	c, err := o.exitClient()
	if err != nil {
		return nil, err
	}
	return c.ListenPacket(ctx, destination)
}

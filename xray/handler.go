// Package xray provides a fixed-peer UDP outbound for embedded Xray-core hosts.
package xray

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"

	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/features/outbound"
	"github.com/xtls/xray-core/transport"
)

// ErrTarget indicates a destination other than the configured UDP peer.
var ErrTarget = errors.New("turnrelay: expected the configured UDP peer")

// OpenPacket opens one independent packet pipe to the configured peer. It must
// honor cancellation during setup. The handler closes each successful result.
type OpenPacket func(context.Context) (net.PacketConn, error)

// Handler owns the lifetime of all flows dispatched through it.
type Handler struct {
	tag  string
	peer netip.AddrPort
	open OpenPacket

	mu       sync.Mutex
	lifetime context.Context
	stop     context.CancelFunc
	flows    sync.WaitGroup
}

var _ outbound.Handler = (*Handler)(nil)

// New binds an outbound to a single IP and port. Pass the *net.UDPAddr of the
// paired TurnRelay server. Register the result with Xray's outbound manager.
func New(tag string, peer net.Addr, open OpenPacket) (*Handler, error) {
	addr := endpoint(peer)
	if !addr.IsValid() || addr.Addr().IsUnspecified() || addr.Addr().IsMulticast() {
		return nil, ErrTarget
	}
	if open == nil {
		return nil, errors.New("turnrelay: missing packet factory")
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Handler{tag: tag, peer: addr, open: open, lifetime: ctx, stop: stop}, nil
}

func endpoint(addr net.Addr) netip.AddrPort {
	udp, ok := addr.(*net.UDPAddr)
	if !ok || udp == nil || udp.Port < 1 || udp.Port > 65535 || udp.Zone != "" {
		return netip.AddrPort{}
	}
	return netip.AddrPortFrom(udp.AddrPort().Addr().Unmap(), uint16(udp.Port))
}

func (h *Handler) Tag() string                          { return h.tag }
func (h *Handler) SenderSettings() *serial.TypedMessage { return nil }
func (h *Handler) ProxySettings() *serial.TypedMessage  { return nil }
func (h *Handler) Start() error                         { return h.lifetime.Err() }

// Close prevents new flows and waits for in-flight pipes to close.
func (h *Handler) Close() error {
	h.mu.Lock()
	h.stop()
	h.mu.Unlock()
	h.flows.Wait()
	return nil
}

func (h *Handler) matches(dest xnet.Destination) bool {
	return dest.Network == xnet.Network_UDP && dest.Address != nil &&
		dest.Address.Family().IsIP() && endpoint(dest.RawNetAddr()) == h.peer
}

// Dispatch serves a single interruptible Xray link. Xray reports asynchronous
// failures via session.TrackedConnectionError and termination of the link.
func (h *Handler) Dispatch(ctx context.Context, link *transport.Link) {
	h.mu.Lock()
	closed := h.lifetime.Err() != nil
	if !closed {
		h.flows.Add(1)
	}
	h.mu.Unlock()

	var pumps sync.WaitGroup
	err := net.ErrClosed
	if !closed {
		err = h.run(ctx, link.Reader, link.Writer, &pumps)
	}
	// Wake both sides even when one is blocked on a full Xray pipe.
	common.Interrupt(link.Reader)
	common.Interrupt(link.Writer)
	pumps.Wait()
	if !closed {
		h.flows.Done()
	}
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, context.Canceled) {
		session.SubmitOutboundErrorToOriginator(ctx, err)
	}
}

func (h *Handler) run(ctx context.Context, r buf.Reader, w buf.Writer, pumps *sync.WaitGroup) error {
	outs := session.OutboundsFromContext(ctx)
	if len(outs) == 0 || outs[len(outs)-1] == nil {
		return ErrTarget
	}
	ob := outs[len(outs)-1]
	if !h.matches(ob.Target) || (ob.OriginalTarget.IsValid() && !h.matches(ob.OriginalTarget)) {
		return ErrTarget
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stop := context.AfterFunc(h.lifetime, func() { cancel(context.Canceled) })
	defer stop()
	if err := ctx.Err(); err != nil {
		return err
	}
	pc, err := h.open(ctx)
	if err != nil {
		return err
	}
	if pc == nil {
		return errors.New("turnrelay: packet factory returned nil")
	}
	defer pc.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok {
		if err := pc.SetDeadline(deadline); err != nil {
			return err
		}
	}

	pumps.Go(func() { cancel(h.send(r, pc)) })
	pumps.Go(func() { cancel(h.receive(pc, w)) })
	<-ctx.Done()
	return context.Cause(ctx)
}

func (h *Handler) send(r buf.Reader, pc net.PacketConn) error {
	peer := net.UDPAddrFromAddrPort(h.peer)
	for {
		packets, err := r.ReadMultiBuffer()
		writeErr := h.writePackets(pc, peer, packets)
		buf.ReleaseMulti(packets)
		if writeErr != nil {
			return writeErr
		}
		if err != nil {
			return err
		}
	}
}

func (h *Handler) writePackets(pc net.PacketConn, peer net.Addr, packets buf.MultiBuffer) error {
	for _, packet := range packets {
		if packet.UDP != nil && !h.matches(*packet.UDP) {
			return ErrTarget
		}
		n, err := pc.WriteTo(packet.Bytes(), peer)
		if err != nil {
			return err
		}
		if n != int(packet.Len()) {
			return io.ErrShortWrite
		}
	}
	return nil
}

func (h *Handler) receive(pc net.PacketConn, w buf.Writer) error {
	// Read a whole UDP packet before moving it into a single Xray buffer.
	var raw [65535]byte
	peer := xnet.DestinationFromAddr(net.UDPAddrFromAddrPort(h.peer))
	for {
		n, from, err := pc.ReadFrom(raw[:])
		if err != nil {
			return err
		}
		if n == 0 || endpoint(from) != h.peer {
			continue
		}
		packet := buf.NewWithSize(int32(n))
		packet.Write(raw[:n])
		dest := peer
		packet.UDP = &dest
		if err := w.WriteMultiBuffer(buf.MultiBuffer{packet}); err != nil {
			return err
		}
	}
}

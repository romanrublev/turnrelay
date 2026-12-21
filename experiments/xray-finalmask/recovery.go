package finalmask

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"time"

	"github.com/romanrublev/turnrelay"
)

// Core v1.0.1 echoes mux probes every second even with idle applications,
// but its supervisor keeps the last worker and zombie expiry takes 120s.
// On this loopback path three seconds of silence at the TURN socket is
// enough to retire it. The next write fails and Core retries with backoff.
const turnSilence = 3 * time.Second

type watchedTURN struct{ net.Conn }

// DialWithRecovery is an opt-in turnrelay.Config.DialContext for resolved
// UDP TURN endpoints. Its three-second silence policy is tuned for loopback.
//
// Deprecated: Retained as a loopback comparison control. TURN traffic
// can hide a lost path and early socket closure can delay allocation
// cleanup. Use ClientWithRecovery with a cooperating exit instead.
func DialWithRecovery(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "udp" && network != "udp4" && network != "udp6" {
		return nil, turnrelay.ErrTCPUnsupported
	}
	endpoint, err := netip.ParseAddrPort(addr)
	if err != nil || !validEndpoint(endpoint) {
		return nil, &net.AddrError{Err: "invalid TURN endpoint", Addr: addr}
	}
	if ctx == nil {
		return nil, errors.New("finalmask: missing dial context")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	// Wrapping a UDPConn skips Core's buffer tuning. Keep the same sizes.
	if udp, ok := conn.(*net.UDPConn); ok {
		_ = udp.SetReadBuffer(640 * 1024)
		_ = udp.SetWriteBuffer(640 * 1024)
	}
	return watchedTURN{conn}, nil
}

func (c watchedTURN) Read(p []byte) (int, error) {
	if err := c.SetReadDeadline(time.Now().Add(turnSilence)); err != nil {
		_ = c.Close()
		return 0, err
	}
	n, err := c.Conn.Read(p)
	// Pion stops reading on any error. Retire the socket as well so
	// that a write cannot keep succeeding without an inbound reader.
	if err != nil {
		_ = c.Close()
	}
	return n, err
}

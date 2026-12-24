# Xray UDP FinalMask and mKCP over TurnRelay

This experimental Go module connects independent clients to one mKCP
listener. The default fixture gives each client a TurnRelay Core v1.1.0 session. A change of
TURN allocation can keep the same mKCP stream when the authenticated mux
session survives. The [loopback results](RESULTS.md) compare that behavior
with direct mKCP and a standard TURN client.

The lab pins Xray-core v26.12.22 (`cb0b20ee851d`) and uses its Go APIs.
Xray's built-in `turn` mask is a separate TURN client. The paired mask
in this lab has no stock JSON registration. The [TurnRelay outbound](../../xray/README.md)
in this checkout targets the same Xray release and has its own lifecycle.

The [two-node Docker experiment](NODES.md) compares end-to-end recovery
with socket silence under delay, loss and short outages. Run
`make xray-nodes` with the local image described there.

The [two-host UDP trial](WAN.md) tested one TURN restart on a WAN
route through a VPN. The [minimal Xray test](testdata/peer-contract/)
isolates mKCP peer identity without a relay or a TurnRelay dependency.

The [transport experiment](TRANSPORTS.md) uses the local core to compare
UDP, TCP and verified TLS to TURN. Run `make xray-transports` separately.
The default module uses published Core v1.1.0. Historical results identify
the Core version used in each trial.

The [dynamic example](../../examples/xray-dynamic/README.md) uses three
independent TURN accounts and a local HTTPS issuer. Run `make xray-dynamic`
at the repository root. See [renewal and shared rate limits](PROVIDERS.md)
for test results with one and two clients. See [rotation under loss and on
a WAN](ROTATION.md) for the single-worker UDP trials.

## Reproduce

From the repository root with Go 1.27 and a C compiler, run

```sh
make xray-finalmask
cd experiments/xray-finalmask
FINALMASK_CLIENTS=50 go test -race -v -count=1 -run '^TestMKCPMultiClient$' .
FINALMASK_CLIENTS=50 go test -race -v -count=3 -run '^TestMKCPMultiClientAuto$' .
FINALMASK_RESTARTS=5 go test -race -v -count=1 -run '^TestMKCPAutoRecovery$' .
```

The commands above use IPv4 loopback. The fixture starts Pion TURN,
generates a DTLS certificate, pins its fingerprint and authenticates the
mux sessions with a test password. The default fixture timeout is 15 s.
The repeated recovery test budgets 15 s per restart. Once dependencies
are cached, set `GOPROXY=off` for offline runs.

## Embed the experimental package

This module has no published version. From the host module, point Go
at the lab in this checkout. Use a host that can build with the same
Xray-core release.

```sh
lab=/absolute/path/to/turnrelay/experiments/xray-finalmask
module=github.com/romanrublev/turnrelay/experiments/xray-finalmask
go mod edit -replace="$module=$lab" -require="$module@v0.0.0"
```

Import `github.com/romanrublev/turnrelay/experiments/xray-finalmask` as
`finalmask` and run `go mod tidy` in the host. Construct the client and
listener independently.

```go
// Client side, after starting the dialer and waiting for readiness.
// Both peers must support these probes. Leave cfg.DialContext unchanged.
clientSettings := &internet.MemoryStreamConfig{
    ProtocolSettings: kcp.NewConfig(),
    FinalMask:        finalmask.ClientWithRecovery(dialer),
}

// Server side. Feed accepted SRTP connections into server.Handle.
// local is the listener's netip.AddrPort.
server, mask, err := finalmask.NewServer(mux.ServerOptions{
    Password: password,
    AllocationIdleTimeout: 5 * time.Second, // two-node lab setting
}, local)
if err != nil {
    return err
}
defer server.Close()
serverSettings := &internet.MemoryStreamConfig{
    ProtocolSettings: kcp.NewConfig(),
    FinalMask:        mask,
}
```

Pass the client settings to `kcp.DialKCP` and the server settings to
`kcp.NewListener`. See [the complete fixture](handover_test.go) for the
accept loop, credentials, readiness and teardown. Use one reader per
client dialer and one listener per mux server. Closing the server packet
connection closes that mux server. The host owns the dialers and must
close them. `NewServer` requires a password and a valid local endpoint.
Queue depths are limited to 65,536 entries each. Zero selects Core's
defaults. This integration is for UDP only. It does not configure TCP,
a general UDP proxy, platform routing or Xray socket options.

## Packet contract

- `HandleDial` and `HandleListen` skip Xray's base UDP sockets. The client
  checks the configured exit, accepts Xray's `0.0.0.0:0` write placeholder
  and sends only to that exit.
- mKCP indexes a conversation by IP, port and conversation number.
  The server maps each live `mux.SessionAddr` to a synthetic address in
  `2001:db8::/32` with port 1, starting at `[2001:db8::1]:1`. No IPv6
  socket is required. These addresses appear in `RemoteAddr` as metadata.
  Never treat them as proof that a client is local. The table keeps at most
  256 routes per listener. It checks `HasSession` on reads and replies
  and reclaims expired routes on admission. The mux grace period keeps
  routes alive during reconnects. A retired address never goes to another
  session on that listener. The mapping assumes independent sessions have
  distinct IDs. If a host reuses an ID between checks, `HasSession`
  cannot distinguish generations. Excess arrivals are dropped without stopping
  existing readers. This bound applies to the mapping, not TURN allocation
  quotas or the number of sessions in the underlying mux.
- A zero prefix keeps data distinct from reserved mux messages. Both
  ends require this framing. Each payload must contain 1–1399 bytes,
  including mKCP headers. Xray's default mKCP MTU here is 1350.

## Recovery and failure boundaries

Choose one client policy. The default `Client` leaves handover to the
host. Use `Dialer.Handover` if the host knows when the network changes.

**End-to-end detection.** `ClientWithRecovery` adds a 16-byte request every
500 ms while at least one worker is active. Within the authenticated mux
session a request has prefix 1, version 1 and a fresh 14-byte nonce.
The matching server answers on the same session with prefix 2 and the
same version and nonce. The reader consumes these frames below mKCP.
Only a matching reply less than two seconds old counts. After four seconds
of silence, the monitor checks replies already queued during sampling
before asking Core to hand over the path. With no valid
reply the retry interval is at least eight seconds. An inactive pool is
left to Core. An unrelated worker restart cannot refresh the observation
window of a multi-worker pool. Probes check the session as a whole,
not each allocation separately.

Both ends need continuous packet reads. Use a matching upgraded server.
An old server silently drops the probes. Delayed responses, a stalled
reader, a full reply queue or expired write deadlines can cause
unnecessary handovers. Canceling the dial context ends
the packet view. The host still closes the dialer. A new server accepts
ordinary `Client` traffic without requiring any probes.

**Deprecated socket-silence control.** The previous experiment pairs `Client` with
`cfg.DialContext = finalmask.DialWithRecovery`. It closes a UDP socket
after three seconds without an incoming packet. TURN control traffic can
keep the socket active even when the exit cannot reply. Do not combine
this hook with `ClientWithRecovery`. The two-node lab recorded outstanding
allocations in some socket-timeout trials. See [measurements](NODES.md).

Loopback tests use two-second allocation idle expiry at the exit.
The two-node lab uses five seconds. Neither establishes behavior after
an exit restart or mux session expiry. Tests force mKCP termination.
`TestMKCPPathRecovery` checks two consecutive restarts on the original stream.
`TestPathIdle` verifies that healthy idle readers do not trigger handover.

- `TestMKCPHandover` and `TestMKCPAutoRecovery` verify 32 KiB each way
  before and after a TURN restart on the same address. They require a
  worker restart, allocation counts 1 → 0 → 1 and one original stream.
- `TestMKCPMultiClient` changes the first client's allocation. All clients
  exchange tagged bytes concurrently. `TestMKCPMultiClientAuto` restarts
  the shared TURN server without an application signal. Both tests
  default to three clients and accept `FINALMASK_CLIENTS` from 1 to 256.
  They require zero mKCP streams and zero TURN allocations after teardown.
- Packet tests cover reserved prefixes, size limits, isolation, expiry
  and capacity. Recovery tests also check silence, healthy application
  idle and cancellation.

# Xray UDP FinalMask and mKCP over TurnRelay

This experimental Go module connects independent clients to one mKCP
listener. Each client owns a TurnRelay Core v1.0.1 session. A change of
TURN allocation can keep the same mKCP stream when the authenticated mux
session survives. The [loopback results](RESULTS.md) compare that behavior
with direct mKCP and a standard TURN client.

The lab pins Xray-core `900fb489636b` and uses its Go APIs. It has no
stock Xray JSON registration. The [released outbound](../../xray/README.md)
uses a different Xray revision and has its own lifecycle.

## Reproduce

From the repository root with Go 1.27 and a C compiler, run

```sh
make xray-finalmask
cd experiments/xray-finalmask
FINALMASK_CLIENTS=50 go test -race -v -count=1 -run '^TestMKCPMultiClient$' .
FINALMASK_CLIENTS=50 go test -race -v -count=3 -run '^TestMKCPMultiClientAuto$' .
FINALMASK_RESTARTS=5 go test -race -v -count=1 -run '^TestMKCPAutoRecovery$' .
```

All sockets in the tests use IPv4 loopback. The fixture starts Pion TURN,
generates a DTLS certificate, pins its fingerprint and authenticates the
mux sessions with a test password. The default fixture timeout is 15 s.
The repeated recovery test budgets 15 s per restart. Once dependencies
are cached, set `GOPROXY=off` for offline runs.

## Embed the experimental package

This module has no published version. From the host module, point Go
at the lab in this checkout. Use a host that can build with the same
Xray development snapshot.

```sh
lab=/absolute/path/to/turnrelay/experiments/xray-finalmask
module=github.com/romanrublev/turnrelay/experiments/xray-finalmask
go mod edit -replace="$module=$lab" -require="$module@v0.0.0"
```

Import `github.com/romanrublev/turnrelay/experiments/xray-finalmask` as
`finalmask` and run `go mod tidy` in the host. Construct the client and
listener independently.

```go
// Client side, before turnrelay.New(cfg). Optional, tuned for the lab.
cfg.DialContext = finalmask.DialWithRecovery

// After starting the client dialer and waiting for readiness.
clientSettings := &internet.MemoryStreamConfig{
    ProtocolSettings: kcp.NewConfig(),
    FinalMask:        finalmask.Client(dialer),
}

// Server side. Feed accepted SRTP connections into server.Handle.
// local is the listener's netip.AddrPort.
server, mask, err := finalmask.NewServer(mux.ServerOptions{
    Password: password,
    AllocationIdleTimeout: 2 * time.Second, // lab setting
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
  127/8. These addresses are metadata only. The table keeps at most
  256 routes per listener. It checks `HasSession` on reads and replies
  and reclaims expired routes on admission. The mux grace period keeps
  routes alive during reconnects. A retired address never goes to another
  session on that listener. Excess arrivals are dropped without stopping
  existing readers. This bound applies to the mapping, not TURN allocation
  quotas or the number of sessions in the underlying mux.
- A zero prefix keeps data distinct from reserved mux messages. Both
  ends require this framing. Each payload must contain 1–1399 bytes,
  including mKCP headers. Xray's default mKCP MTU here is 1350.

## Recovery and failure boundaries

The explicit path calls `Dialer.Handover` when the host learns that the
network changed. The opt-in `DialWithRecovery` hook instead watches the
connected UDP socket to TURN. Core sends a mux probe every second even
when the application is idle. After three seconds without an incoming
packet, the hook closes the socket. Core retries the worker with its
usual backoff after an I/O failure. The lab sets mux allocation idle
expiry to two seconds and keeps the mux server running across the restart.

Three seconds is a loopback setting. Delayed or lost probes can trigger a
needless reconnect. Other inbound TURN traffic can hide a failure beyond
the relay. No test establishes behavior on WANs, after an exit restart or
after mux session expiry. The tests force mKCP termination on teardown.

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

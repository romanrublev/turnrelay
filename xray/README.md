# TurnRelay Core for embedded Xray

An experimental Go outbound for an application embedding Xray-core. The adapter
uses the public outbound manager in Xray v26.11.9 (`676eaf66f8f0`). A host must
register the handler in Go. Stock Xray JSON configuration cannot load it.

Each Xray UDP flow opens its own TurnRelay session. The only destination is the
paired TurnRelay node. TURN provides a relay allocation between the two nodes.
The far end must speak the matching TurnRelay transport and handle the
datagrams. This adapter does no DNS resolution, TCP forwarding, destination
encapsulation or general Internet egress.

## Register a handler

Install the core and the separately tagged experimental adapter
(`xray/v0.1.2`) in your Go 1.27 host module.

```sh
go get github.com/romanrublev/turnrelay@v1.1.0
go get github.com/romanrublev/turnrelay/xray@v0.1.2
```

Use the Xray pseudo-version in [go.mod](go.mod). For local development,
see the [checkout instructions](../docs/migration.md#build-locally).

The following function takes an embedded instance configured with the
dispatcher and outbound manager. Call it before `v.Start()`. Supply an
authorized TURN endpoint and credentials in `cfg`, set `cfg.Server` to the
paired node's IP and port, and configure its matching mode, password and
certificate fingerprint. The example uses one worker per flow.

```go
package host

import (
    "context"
    "net"

    "github.com/romanrublev/turnrelay"
    trx "github.com/romanrublev/turnrelay/xray"
    "github.com/xtls/xray-core/core"
    "github.com/xtls/xray-core/features/outbound"
)

func register(ctx context.Context, v *core.Instance, cfg turnrelay.Config) error {
    cfg.Connections = 1
    peer := net.UDPAddrFromAddrPort(cfg.Server)
    handler, err := trx.New("paired", peer, func(flow context.Context) (net.PacketConn, error) {
        return turnrelay.OpenPacket(flow, cfg)
    })
    if err != nil {
        return err
    }
    manager := v.GetFeature(outbound.ManagerType()).(outbound.Manager)
    return manager.AddHandler(ctx, handler)
}
```

Route the peer's UDP traffic to `paired`. The first registered outbound is
Xray's default. In a dedicated instance with this handler as the default,
use `core.Dial(flowCtx, v, xnet.DestinationFromAddr(peer))` with
`xnet "github.com/xtls/xray-core/common/net"`. See the working host in
[handler_test.go](handler_test.go) and [the paired-node test](turnrelay_test.go).

## Contract and limits

- Pass an unscoped `*net.UDPAddr` with a concrete IP and nonzero port. Both
  the session destination and any packet override must match it. Replies
  from other addresses are dropped. Xray dispatch is asynchronous. A rejected
  flow closes the link and reports `ErrTarget` through
  `session.TrackedConnectionError`. A successful dial alone does not establish
  that the peer is reachable.
- The factory must honor cancellation and transfer a fresh, independent
  `net.PacketConn` to the handler. Sharing a single dialer's receive queue
  across flows would mix replies. Bound concurrency and worker counts in the
  host because every flow consumes its own TURN allocations.
- Use a cancellable context with a deadline for the entire flow, including
  setup. Cancel it when closing the connection. In this Xray version,
  `core.Dial` ignores the returned connection's deadline setters, and closing
  it alone cannot interrupt a pending factory call. The adapter forwards
  context deadlines to the packet pipe. Handler shutdown cancels outstanding
  opens, closes active pipes and waits for both directions to stop. Use
  interruptible Xray links. Call `v.Close()` at shutdown, or close the handler
  explicitly if removing it from the manager.
- Send one nonempty datagram per Xray buffer. With `core.Dial`, keep each
  write within the core budget of 1400 bytes and the path MTU after overhead.
  Xray also has an 8192-byte buffer. Xray splits larger writes before dispatch. Read with
  enough space for the whole datagram. The adapter adds no framing.

## Verify

Run `make xray` and `make xray-main` from the repository root to vet and
race-test the pinned release and main snapshot. Tests use loopback sockets,
the real Xray manager and dispatcher, local Pion TURN, SRTP and an
authenticated TurnRelay mux server. They require no external TURN service.

[`TestTurnRelayRestart`](turnrelay_test.go) keeps two Xray UDP flows open
across a TURN restart on the same address. It checks distinct mux sessions,
their continuity after reconnect, and exact replies sent in reverse order.
Closing Xray must stop both worker pools and close both flows.

The test host retains a separate `turnrelay.Dialer` per flow and calls
`Handover` explicitly. It waits for the old peer handlers to exit with a
two-second allocation idle timeout (the default is 90 seconds). A stale
allocation can still consume replies during that interval. The test does
not measure automatic outage detection, recovery time or packet loss.

The Xray main snapshot `900fb489636b` moved the manager and link types.
[The compatibility patch](compat/900fb489636b.patch) adapts this module
and its test host for that exact snapshot. It leaves Xray itself untouched.
The temporary copy pins `go-internal` so `go mod tidy` can resolve `fmtsort`
for the `yaml.v2` tests without looking up the latest version. Run these
commands from this directory.

```sh
root=$(cd .. && pwd)
tmp=$(mktemp -d)
cp -R . "$tmp/"
cd "$tmp"
git apply compat/900fb489636b.patch
go mod edit -replace=github.com/romanrublev/turnrelay="$root" \
    -require=github.com/rogpeppe/go-internal@v1.16.0 \
    -require=github.com/xtls/xray-core@v1.260327.1-0.20261221023941-900fb489636b
go mod tidy
go test -race ./...
```

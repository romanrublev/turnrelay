# TurnRelay Core for embedded Xray

An experimental Go outbound for an application embedding Xray-core. The adapter
uses the public outbound manager in Xray [v26.12.31](https://github.com/XTLS/Xray-core/releases/tag/v26.12.31) (`b1ed35bdafa1`). A host must
register the handler in Go. Stock Xray JSON configuration cannot load it.

Each Xray UDP flow opens its own TurnRelay session. The only destination is the
paired TurnRelay node. TURN provides a relay allocation between the two nodes.
The far end must speak the matching TurnRelay transport and handle the
datagrams. This adapter does no DNS resolution, TCP forwarding, destination
encapsulation or general Internet egress.

**Core v1.2.0.** See [temporary TURN credentials](../docs/providers.md)
for renewal and fallback in a Go host. Run `make xray-providers` at the
repository root to exercise the pinned adapter with the local Core.

## Register a handler

For **Xray-core v26.12.31**, use the [local build instructions](../docs/migration.md#build-locally)
with the `xray/v0.3.0` candidate. The [paired example](../examples/xray-paired/)
already selects this checkout. Run `make xray-paired` at the repository root.

**Upgrading from v0.2.x**. Xray now stores a [single outbound](https://github.com/XTLS/Xray-core/pull/7830)
in each context. Hosts calling `core.Dial` need no changes. Hosts constructing
contexts directly must use `session.ContextWithOutbound(ctx, ob)`. Missing
outbounds and mismatched original targets are rejected before opening a socket.

For Xray-core v26.12.22, use the published adapter in a host without local replacements.

```sh
go get github.com/romanrublev/turnrelay@v1.2.0 github.com/romanrublev/turnrelay/xray@v0.2.1
```

**Upgrading from v0.1.x**. Register via `v.Outbound.AddHandler` in
Xray-core v26.12.22 or v26.12.31. Direct callers of `Handler.Dispatch` must pass
`*buf.Link` from `github.com/xtls/xray-core/common/buf`.
For Xray-core v26.11.9, keep
[`xray/v0.1.2`](https://github.com/romanrublev/turnrelay/tree/xray/v0.1.2/xray).

After adding the imports, run `go mod tidy` and compare
`go list -m github.com/xtls/xray-core` with the manifest for your adapter version. Go resolves
the release by commit because the module path has no `/v26` suffix.
See the [paired example](../examples/xray-paired/) for a complete host.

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
    return v.Outbound.AddHandler(ctx, handler)
}
```

Route the peer's UDP traffic to `paired`. The first registered outbound is
Xray's default. In a dedicated instance with this handler as the default,
use `core.Dial(flowCtx, v, xnet.DestinationFromAddr(peer))` with
`xnet "github.com/xtls/xray-core/common/net"`. See the working host in
[handler_test.go](handler_test.go) and [the paired-node test](turnrelay_test.go).

## Contract and limits

- Pass an unscoped `*net.UDPAddr` with a concrete IP and nonzero port. The
  destination, original target (if set) and any packet override must match it. Replies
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
  interruptible Xray links. Call `v.Close()` at shutdown. Calling
  `v.Outbound.RemoveHandler(ctx, "paired")` closes the tagged handler and
  its active flows.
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

`make xray-main` repeats the adapter tests on the earlier snapshot
`dac0d69edc43` with the local core. Both versions use the same source.
For a moving target, `make xray-tip` resolves upstream `main` once and
checks the adapter and the separate FinalMask experiment in temporary
copies. It needs network access and prints the tested commit.

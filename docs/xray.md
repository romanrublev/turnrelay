# Xray-core integration decision

The [xray/v0.3.0 adapter](../xray/README.md) pairs
Core v1.2.0 with embedded Xray-core [v26.12.31](https://github.com/XTLS/Xray-core/releases/tag/v26.12.31)
(`b1ed35bdafa1`). Register it in Go. Stock JSON alone cannot load it.
For v26.12.22, keep `xray/v0.2.1`. For v26.11.9, keep `xray/v0.1.2`.

## Try the paired outbound

From the repository root with Go 1.27, run `make xray-paired` or
`(cd examples/xray-paired && go run .)`. The [paired example](../examples/xray-paired/README.md)
uses Core v1.2.0 and the fixed-peer adapter. It checks replies on two
independent Xray UDP flows before and after restarting a local Pion TURN
server. The host retains a dialer per flow and signals `Handover` explicitly. A successful TurnRelay
write only confirms queueing. Check an application reply after switching paths.

## Try UDP FinalMask separately

`make xray-finalmask` runs the [loopback mKCP experiment](../experiments/xray-finalmask/README.md)
with client and server on Xray-core v26.12.31.
Independent clients share one mKCP listener. The tests cover explicit
handover, the legacy three-second TURN socket timeout and a separate
opt-in `ClientWithRecovery` that checks for fresh replies from the exit.
The latter requires a matching server and continuous reads on both ends.
Use only one recovery policy at a time. Core defaults stay unchanged.

The [two-container lab](../experiments/xray-finalmask/NODES.md) runs
the client in one container and Pion TURN and the exit as separate
processes in the other. It varies delay and loss on the client-facing
path. Its 18-second echo deadline and five-second allocation idle timeout
differ from the [loopback comparison](../experiments/xray-finalmask/RESULTS.md).
A [separate single WAN trial](../experiments/xray-finalmask/WAN.md) recovered
the original stream in 4.94 seconds over a VPN route. The client-to-TURN
leg crossed the network. The exit stayed up on the TURN host. These
experiments do not establish recovery from an exit restart.

The Go host supplies the mask directly. The listener exposes a synthetic
`2001:db8::/32` address with port 1 through mKCP's `RemoteAddr`. Treat it only as a session
identifier. Do not use it to grant localhost privileges or attribute
traffic to an IP. The experiment excludes arbitrary UDP destinations and
stock JSON configuration.

The experiment and the outbound have separate Go modules.
`make check-xray-examples` verifies that the two examples and the adapter
resolve the same Xray version. The historical comparison below continues
to use the original PR commit.

## Why an external outbound

Xray-core v26.12.31 includes the [client-side TURN mask](https://github.com/XTLS/Xray-core/tree/v26.12.31/transport/internet/finalmask/turn)
from [#7532](https://github.com/XTLS/Xray-core/pull/7532). It connects to the TURN
server over UDP. [TCP and TLS](https://github.com/XTLS/Xray-core/issues/7753) are under discussion.
Use that path for standard TURN allocations to UDP destinations.

TurnRelay owns a session with one specific remote node. The node speaks
TurnRelay framing, including session and probe messages. Passing arbitrary
destinations to this pipe would lose the destination contract. The adapter
therefore registers a fixed-peer outbound through Xray's public manager.
Each flow gets its own socket and receive queue. The host chooses how many
sessions it can afford. XHTTP and XDRIVE do not supply this packet contract.

## Evidence and limits

- [Adapter integration test](../xray/turnrelay_test.go) uses the real Xray dispatcher,
  Pion TURN, a local SRTP listener and an authenticated mux peer. It checks
  both the request and its reply.
- [Adapter tests](../xray/handler_test.go) cover isolation, rejection of
  other destinations, cancellation, shutdown and blocked setup. The adapter
  cannot make a factory that ignores context cancellable.
- Xray v26.12.31 exposes `v.Outbound` and `v.Dispatcher` on the instance.
  The handler implements `app/outbound.Handler` with `*buf.Link` and reads
  the UDP destination via `session.OutboundFromContext`.
  `make xray-main` repeats the adapter tests on snapshot `dac0d69edc43`
  with the same Go source. `make xray-tip` checks the current upstream branch.
- The released outbound supports fixed-peer UDP only. It has no TCP or
  FinalMask support. Neither loopback exercise measures WAN recovery.

## Xray integration discussion

The [Xray discussion #7718](https://github.com/XTLS/Xray-core/discussions/7718) asks whether an
external UDP mask may supply a stable logical peer address to mKCP.
The [follow-up](https://github.com/XTLS/Xray-core/discussions/7718#discussioncomment-20689058)
proposes TCP and TLS for the built-in TURN client. The paired mask and
its tests stay in TurnRelay.

On 2026-12-21 [#7532](https://github.com/XTLS/Xray-core/pull/7532) was open at
`08c59e75ed22`. Its [author's update](https://github.com/XTLS/Xray-core/pull/7532#issuecomment-7795352915)
describes the move to the owner context and server-specific credentials.
The [loopback comparison](../experiments/xray-finalmask/RESULTS.md)
uses this exact PR revision for every arm, including direct mKCP. The
standard mask is client-only. The paired mask requires a cooperating exit.

| Contract | Standard TURN proposal | Paired outbound |
| --- | --- | --- |
| Routing | UDP destinations retained | One configured IP and port, checked on every override |
| Lifetime | Allocation shared by outbound sessions | Separate flow context and receive queue |
| Remote end | Standard TURN peer | TurnRelay-aware session endpoint |
| Allocation budget | One per outbound in the proposal | Normally flows × workers, plus transient reconnects |
| Reuse | Reuse the upstream path when ordinary TURN suffices | Remain external if existing registration covers the use case |

### Reproduce the peer address change

The [standalone test](../experiments/xray-finalmask/testdata/peer-contract/README.md)
exercises mKCP with an in-memory UDP mask and no TURN server. It checks
whether the original stream survives a change of route. The implementation
remains external to Xray-core. See the [upstream contribution rules](https://github.com/XTLS/Xray-core/blob/main/CONTRIBUTING.md)
before proposing an upstream change.

### Reproduce the integration

Use a clean checkout with Go 1.27 and a C compiler. No external relay or
credentials are necessary. Dependencies must be cached or downloadable.

```sh
make xray
make xray-main
make xray-finalmask
# Optional, downloads and builds the pinned PR if missing from the Go cache.
TRIALS=1 make xray-compare > comparison.jsonl
make candidate
(cd xray && go test -race -v -count=3 -timeout=90s ./...)
```

- [Dispatch](../xray/handler_test.go) checks independent links, reversed
  replies and rejected destinations, including packet overrides. Shutdown
  during open must release the factory and close the link.
- [Paired exchange](../xray/turnrelay_test.go) checks the real local path.
  `TestTurnRelayRestart` also verifies two live Xray links across a Pion
  restart on the same address. It expects two allocations before restart,
  zero after restart, two after reconnection and zero on shutdown. The host
  explicitly signals handover after waiting for the old peer handlers to
  leave. The test shortens their idle timeout to two seconds. This does
  not establish automatic outage detection.
- [Candidate simulation](release-v1.md#prepare-local-manifests) tests the
  local Core with the published Xray adapter in a host without replacements.
- [Network experiments](benchmarks.md) characterize the core separately.
  They do not measure an Xray deployment.

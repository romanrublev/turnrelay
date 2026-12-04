# Xray-core integration decision

**Local proposal.** No issue, patch or PR has been sent to XTLS.

## Why an external outbound

[XTLS/Xray-core #7532](https://github.com/XTLS/Xray-core/pull/7532) discusses
a standard TURN allocation for UDP. The maintainer
[suggested UDP FinalMask](https://github.com/XTLS/Xray-core/pull/7532#issuecomment-7278188198).
That is a useful baseline for standard UDP destinations.

TurnRelay owns a session with one specific remote node. The node speaks
TurnRelay framing, including session and probe messages. Passing arbitrary
destinations to this pipe would lose the destination contract. The prototype
therefore registers a fixed-peer outbound through Xray's public manager.
Each flow gets its own socket and receive queue. The host chooses how many
sessions it can afford. XHTTP and XDRIVE do not supply this packet contract.

## Evidence and limits

- [Executable example](../xray/turnrelay_test.go) uses the real Xray dispatcher,
  Pion TURN, a local SRTP listener and an authenticated mux peer. It checks
  both the request and its reply.
- [Adapter tests](../xray/handler_test.go) cover isolation, rejection of
  other destinations, cancellation, shutdown and blocked setup. The adapter
  cannot make a factory that ignores context cancellable.
- Stable v26.11.9 uses `features/outbound` and `transport.Link`. The
  [pinned development revision](https://github.com/XTLS/Xray-core/tree/900fb489636b89cb83a7f95c2793b08757f2b0bb)
  exposes the manager on the instance and uses `buf.Link`. The compatibility
  check patches a temporary **adapter** copy. No fork of Xray is required.
- The prototype does not implement a stock JSON transport, a TCP outbound,
  arbitrary destination UDP, or built-in FinalMask support.

## Maintainer handoff

The [discussion draft](xray-discussion.md) asks for design guidance. On
2026-12-21 [#7532](https://github.com/XTLS/Xray-core/pull/7532) was open at
`08c59e75ed22`. Its [author's update](https://github.com/XTLS/Xray-core/pull/7532#issuecomment-7795352915)
describes the move to the owner context and server-specific credentials.
Recheck its status before posting. No benchmark here measures that PR.

| Contract | Standard TURN proposal | Paired prototype |
| --- | --- | --- |
| Routing | UDP destinations retained | One configured IP and port, checked on every override |
| Lifetime | Allocation shared by outbound sessions | Separate flow context and receive queue |
| Remote end | Standard TURN peer | TurnRelay-aware session endpoint |
| Allocation budget | One per outbound in the proposal | Normally flows × workers, plus transient reconnects |
| Reuse | Reuse the upstream path when ordinary TURN suffices | Remain external if existing registration covers the use case |

### Reproduction packet

Use a clean checkout with Go 1.27 and a C compiler. No external relay or
credentials are necessary. Dependencies must be cached or downloadable.

```sh
make xray
make xray-main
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
- [Candidate simulation](../test/compat/consumer.py) checks temporary
  versioned packages with the local replacements removed.
- [Network experiments](benchmarks.md) characterize the core separately.
  They do not measure an Xray deployment.

### Before external contact

1. Share only the design question after the owner approves. The
   [routing guidance](https://github.com/XTLS/Xray-core/blob/main/.github/ISSUE_TEMPLATE/config.yml)
   sends usage questions to Discussions. For an actual Xray feature or
   refactor, open an issue and wait for acceptance per the
   [contribution rules](https://github.com/XTLS/Xray-core/blob/main/CONTRIBUTING.md).
2. If the manager is supported, maintain the external adapter. If a
   reproducible lifecycle gap remains, isolate it in a minimal example
   without TurnRelay before requesting a host API change.
3. Treat this work as agent-assisted with independent agent decisions.
   For an agent-led upstream PR, check current XTLS rules on model attribution,
   full in-PR conversation records and human ownership of review. This
   branch is not a ready upstream PR. Do not send private logs, credentials
   or workspaces. If the disclosure requirements cannot be met, keep the
   implementation external.
4. Review [provenance](../NOTICE), the licenses in the selected build
   and the distribution plan before sharing binaries. Keep the Go adapter
   external unless a separate upstream design is accepted.

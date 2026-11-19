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

## Question for maintainers

Would a small shared test suite for session lifetime, packet boundaries,
recovery and per-flow costs be useful alongside the standard TURN proposal?
What extension point would be appropriate for a paired transport that requires
a distinct remote component? Compare with the standard path under identical
loads before proposing another dependency. Follow [XTLS contribution rules](https://github.com/XTLS/Xray-core/blob/main/CONTRIBUTING.md)
and review [provenance](../NOTICE), GPL-3.0 and Xray's MPL-2.0 before any
distribution decision.

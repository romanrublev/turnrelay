# Is a host-registered outbound the right boundary for paired UDP sessions over TURN?

*Local draft for [Xray-core Discussions](https://github.com/XTLS/Xray-core/discussions). No submission has been made.*

We embed Xray-core in a Go application that needs to exchange datagrams
with a specific peer behind a TURN relay. Both endpoints understand a
session protocol. A flow can replace a failed allocation, and several
allocations can carry one flow. The peer selects the return queue using a
session identifier. There is no field for an arbitrary destination.

[PR #7532](https://github.com/XTLS/Xray-core/pull/7532) already addresses
standard TURN for UDP. Its shared outbound allocation is useful when the
caller expects to retain UDP destination semantics. Our question concerns
the narrower case where the host owns a separate exchange with one paired
peer. If two independent Xray links share a receive queue, either link can
consume the other's response.

Our local prototype registers an outbound through the embedded instance's
manager. Each accepted link gets its own packet connection. We reject other
targets, including per-packet overrides. We close the connection on
cancellation and interrupt the two sides of the Xray link on shutdown.
There are no changes to Xray, its configuration parser or its dependencies.

The cost is one live session per flow. With one worker per session, N
simultaneous flows normally require N TURN allocations. The host must cap
concurrency. We also need a cancellable setup context, since closing a
client connection alone may leave a pending packet factory waiting.

We exercised the dispatcher on v26.11.9 and on commit `900fb489636b`
with a small adapter-only change for the new manager and link types.
Checks include a round trip through a local Pion TURN server, isolation of
two flows with replies in reverse order, rejection of a mismatched packet
destination, and shutdown during setup. In a separate restart test, the
host signals handover on the original dialers after old handlers expire
with a two-second test timeout. Both Xray links then exchange fresh
messages with their original peer session IDs. Closing Xray releases both
allocations. This checks explicit recovery on loopback. We have
no comparison of throughput against #7532.

**Would you recommend keeping this integration entirely in the embedding
application?** In particular, is the outbound manager the intended boundary
for a packet transport whose lifetime belongs to a link? If there is a
better existing hook, which cancellation and destination guarantees can
the host rely on?

We can provide a small regression fixture for those guarantees if useful.
We would seek agreement on scope before proposing any upstream changes.
AI tools assisted with the prototype, tests and this draft.

# Go API contract for TurnRelay Core v1

The v1.0.0 source compatibility policy covers
every public Go package in the root module. See [migration](migration.md)
for 0.x changes and [protocol](protocol.md) for wire formats.

## What a host can depend on

Import `github.com/romanrublev/turnrelay` for one UDP peer per session.
The host owns routing, identity checks, limits on concurrent sessions and
their lifetime. The TURN server relays packets to a compatible paired node.

| Import relative to the module | Supported use |
| --- | --- |
| Root, `provider`, `provider/static` | Host API for fixed-peer sessions, credential callbacks and the static fetcher. Use keyed struct literals to allow new optional fields. |
| `provider/httpturn`, `provider/ice` (since Core v1.2.0) | [HTTPS issuer and ICE server adapters](providers.md). A nonempty `Credential.RequiredTransport` restricts the route to that transport. |
| `obfs.Mode`, `mux.ErrDatagramSize`, `mux.ErrReservedFrame` | Part of the host contract through the root mode alias and observable write errors. Compare errors with `errors.Is`. |
| Other `obfs` and `mux` exports, `relay`, `credpool`, `exit` | Low-level APIs for peer implementations and custom transports. Direct callers own composition, authentication, lifetime and resource limits. The optional exit API uses sing metadata and has its own limits. |
| `obfs/obfstest`, `relay/turntest` | Loopback fixtures for tests only. Their exported declarations have the same compatibility protection. Keep them out of production hosts. |

Throughout v1, keep these import paths public and preserve exported
declarations and documented behavior. Preserve type identity, constant
values, fields, signatures, error identities and existing implementations
of public interfaces. Review additions for source compatibility, including
struct comparability and zero-value behavior. Deprecate in place. Removing
an export, moving a package behind `internal` or requiring a new interface
method needs a new major version. Internal packages, diagnostic strings,
retry timing and undocumented scheduling details are outside the contract.

The [Xray](../xray/README.md) and [sing-box](../singbox/README.md) adapters
have separate modules and release policies.

## Session ownership

| Operation | Lifetime and result |
| --- | --- |
| `OpenPacket(ctx, cfg)` | Starts a new session and waits for one active worker. The context covers setup **and** use. Canceling it or closing the returned `net.PacketConn` shuts down the pool. Setup failure also closes the pool. |
| `New(cfg)`, then `Start(ctx)` | New validates the local configuration without dialing. The first successful Start launches workers and binds the lifetime context. Further starts leave that context unchanged. |
| `WaitReady(ctx, n)` | After Start, wait for at least `n` active workers, with `1 ≤ n ≤ Connections` after defaulting. Give this wait a separate setup deadline so its expiry ends the wait only. |
| `DialContext` or `ListenPacket` | Acquire a connected `net.Conn` or a `net.PacketConn` after Start. Acquisition checks its context on entry and returns without waiting for readiness. The Start context still governs lifetime. A competing acquisition returns `ErrInUse`. |
| Close a manually acquired view | Interrupts blocked I/O and releases the view. Queued datagrams still belong to the session. Use a separate Dialer per independent flow. |
| `Dialer.Close()` | Stops the pool and waits for workers. Safe to repeat. Cancellation initiates shutdown asynchronously. Call Close to wait for completion. Create a new Dialer to restart. |

A worker becomes active after allocation, handshake and sending the initial
control frames. There is no acknowledgement of session acceptance. Verify
an application reply before reporting reachability. Worker failures trigger
retries, so bound setup waits even with a valid configuration.

`Handover(reason)` signals a path change to running workers. Pending signals
can coalesce. It returns without waiting for reconnection. Expect possible
loss and reordering. Keep the reason free of secrets. `Stats()` samples
worker and credential counters separately. `LastError` prefers a recorded
worker error and can remain set after recovery. Treat it as diagnostic text.

## Peer and packets

- Set `Config.Server` to a literal `netip.AddrPort` with a nonzero port.
  Unspecified and multicast addresses are rejected. Unzoned IPv4-mapped
  IPv6 normalizes to IPv4, including in `ServerAddr()`. A mapped address
  with a zone is invalid. Native IPv6 zones must match exactly.
- `DialContext` accepts `udp`, `udp4` or `udp6`. Other networks return
  `ErrTCPUnsupported`. The wrong family or peer returns `ErrPeer`. Both
  acquisition methods accept the peer or `netip.AddrPort{}` as shorthand.
  Failed acquisition returns a nil connection.
- `WriteTo` requires a non-nil `*net.UDPAddr` matching the peer IP, port
  and zone on every call. `ReadFrom` reports the paired node. The connected
  view exposes the same peer via `RemoteAddr`. `LocalAddr` is a placeholder.
- Each successful write queues a copy of one datagram. The send budget is 1 through
  `MaxPayload` (1400 bytes) before wrapping, subject to the path MTU.
  Empty or oversized payloads fail with `mux.ErrDatagramSize`. The prefixes
  `ff 47 52 50`, `ff 50 4e 47` and `ff 41 55 54` are reserved and checked
  first, returning `mux.ErrReservedFrame`. Control traffic is consumed
  internally. Each read consumes one datagram, even on the connected view.
  A short read buffer discards the rest of that datagram.
- An enqueue can succeed with zero active workers. A full queue blocks.
  Deadlines apply to pending and future I/O on the view. Set them for
  reads, writes or both. Extend or clear
  them with a later time or `time.Time{}`. Expiry returns
  `os.ErrDeadlineExceeded`. Closing the view or pool wakes blocked I/O
  with `net.ErrClosed`. An operation already completing can succeed.
  Queued packets stay with the session after an I/O timeout or when you
  close a manually acquired view. Closing the socket returned by `OpenPacket`
  ends the session. Session shutdown can drop queued packets before transmission.

Bound concurrent sessions and outstanding writes in the host. With no
workers draining the default uplink queue, one session can retain
`mux.DefaultUplinkQueue` (256) payloads of 1400 bytes each, or 350 KiB of
payload data. Each blocked writer can hold another copy. Budget separately
for retries, downlink data, workers, sockets and protocol buffers. Measure
peak memory under the host's own traffic and failure conditions.

## Configuration and callbacks

`Connections` defaults to one when zero and supports 1–60 workers.
The default mode is `ModeSRTP`. `ModeDTLS` is legacy. `ModeWrap` requires
a 32-byte `WrapKey` or derives it from a nonempty `Password`.
A nonempty `Password` also enables session authentication in every mode.
`ServerFingerprint` takes the raw 32-byte SHA-256 digest of the peer's
DTLS leaf certificate. Leaving it empty disables pinning. See the
[security model](../SECURITY.md) for peer verification.

Choose exactly one source of authorized TURN credentials for the primary server.

- **Static**. Leave `Provider` empty or use `ProviderStatic`. Supply
  `TURNServer` as host and nonzero numeric port, plus `TURNUsername` and
  `TURNPassword`. Leave `Sources` and `Fetcher` unset.
- **Host callback**. Supply a `provider.Fetcher` with signature
  `func(context.Context, string) (provider.Credential, error)`. Leave
  `Provider` and the three static fields empty. `Sources` holds opaque nonempty IDs and
  defaults to a single ID, `"default"`. Slots select IDs on demand.
  Multiple workers can share one credential. Extra IDs do not guarantee
  failover or a call per ID.

Core v1.2.0 adds [`provider.NewManager`](providers.md). The manager validates
basic fields, copies the relay list and redacts callback errors. `Credential.Validate`
checks structure and freshness. `provider.ValidateRelay` accepts DNS hosts,
IPv4 and bracketed IPv6 with a nonzero port. A direct callback still
owns validation of credential contents.
Validate the username, password and a nonempty list of authorized, usable
`host:port` endpoints before returning a `provider.Credential`. Set `Link`
to the source ID. Give the pool an immutable snapshot, copying `Relays`
if the host will reuse its backing array. Return or wrap
`provider.ErrRateLimited` to pause new fetches for that pool. Existing
usable slots may still serve workers. See `Stats().RefreshPausedUntil`.

### TURN transport and failover

`TURNTransport` accepts `TransportUDP` (default), `TransportTCP` or
`TransportTLS` (TLS over TCP). Legacy `TURNUDP` still maps true to UDP
and false to TCP. Setting both selectors is an error. The fixed peer and
`Dialer.DialContext` still use UDP. An example with two authorized relays
and no plaintext fallback follows.

```go
cfg := turnrelay.Config{
    Server: peer, ServerFingerprint: pinnedExit, Password: sessionPassword,
    TURNServer: "turn.example.org:5349", TURNUsername: userA, TURNPassword: passA,
    TURNTransport: turnrelay.TransportTLS,
    TURNConnectTimeout: 5 * time.Second,
    TURNFallbacks: []turnrelay.TURNEndpoint{{
        Server: "192.0.2.10:5349", Username: userB, Password: passB,
        Transport: turnrelay.TransportTLS,
        TLS: &turnrelay.TLSOptions{ServerName: "backup.example.org"},
    }},
}
```

TLS verifies the original relay hostname or IP against the system roots.
Use `TURNTLS` on the primary and `TLS` on each fallback to override the
expected name or supply a private `RootCAs` pool in Go. A supplied pool
replaces the default roots. `New` copies these options and clones the pools.
TLS settings on a plaintext route are invalid. Relay TLS ends at TURN.
Keep the exit fingerprint and session authentication configured separately.

Each `TURNFallbacks` entry needs an explicit transport. Supply a server and
static credentials for each fallback, or use `TURNEndpoint.Source` with
Core v1.2.0 or later. A named fallback requires `Fetcher` on the primary.
Leave all three static fields empty on that fallback. Core passes the ID
to the same callback and uses a separate pool for the route.
Each worker starts on the primary, moves to the next entry on failed setup,
lost allocation or `Handover`, and wraps around. A healthy fallback stays
in use until another transition. A full cycle of failed setups incurs
backoff. Because the list is cyclic, mixing TLS with UDP or TCP in either
order requires `AllowInsecureFallback: true`. This also permits a switch
to plaintext TURN after a certificate error. Leave it off for TLS-only use.

`TURNConnectTimeout` bounds one attempt from credential acquisition through
TURN allocation. Zero adds a five-second limit with fallbacks and leaves a
single route under the original context. Negative values are invalid.
On every transport, the exit handshake gets a separate budget of the same
length once a handshake slot becomes available. Without an explicit limit
or fallbacks, the exit handshake has a 20-second limit. The wrapper can
time out sooner. Budget separately for the overall `WaitReady`.
Connection setup deadlines do not govern established allocations.
`CredSlots` sums slots across routes and `RefreshPausedUntil` reports the
latest pool pause. Other routes may remain available during that pause.

`Config.DialContext` receives `"udp"` or `"tcp"` and the resolved relay
IP and port. DNS resolution precedes the hook. Return a connected raw socket
and transfer ownership to the session. Core performs TLS on the TCP socket
when requested. The UDP socket must preserve datagrams. Fetch and dial
callbacks must honor cancellation. As required by `net.Conn`, closing a
custom socket must unblock pending reads and writes. Hosts can share a fetcher across
sessions and dials can overlap within one session.
Make callbacks concurrency-safe. Keep `Logf` fast. Avoid calling Close from worker
callbacks because it waits for those workers. Keep errors and log arguments
free of credentials, source IDs and tokens. Logs can include relay addresses.

## Credential lifetime and renewal

By default the root Dialer can reuse cached credentials for new leases
until 7 h 30 min after `FetchedAt`, subject to failure handling. This
cutoff leaves active allocations running. Supply the actual fetch time
for cached results. A zero `FetchedAt` defaults to callback completion.
On Core v1.1.0 or earlier, end the session before a short-lived credential
expires and open a fresh one with renewed credentials.

Starting with Core v1.2.0, set `provider.Credential.ExpiresAt` to enable
[automatic renewal](providers.md). A zero expiry preserves the default
policy. `RefreshAt()` reserves 10% of the issued lifetime, capped at one
minute. New leases stop at the earlier of that point and the normal cache
cutoff. The worker requests a replacement while the existing allocation
is still active. Success rebuilds the allocation on the current route.
On failure the worker can keep using the old allocation until expiry,
then try the next route. The host socket stays open. Allow for packet
loss during reconnection and confirm a fresh peer reply.

When a session has exactly one configured worker and a backup route,
expiry on an active path skips the usual randomized handover delay.
Ordinary failures still use retry pacing. On UDP shutdown Core lets
Pion retry a lost zero-lifetime TURN Refresh within the existing 250 ms
socket shutdown budget. Remote deletion remains best effort. A successful
local close cannot prove the server received it.

## Single-worker listeners

Core v1.2.0 adds `mux.ServerOptions.SinglePath`. Enable it only when
**every** client on the listener uses one worker per session. A later
authenticated `Handle` for the same session retires its previous path
while preserving the session address and queue. The server orders paths
by admission time. An earlier admission that finishes authentication late
cannot displace a newer authenticated path. Failed authentication leaves
the path intact.
Do not infer client connection order from server admission order.

The default remains false. Keep it false for multiple workers or mixed
listeners so concurrent allocations can share downlink traffic. This is
a server setting and requires no wire format change.

## Checking the contract

Run `make api-check` to compare the exports of all three modules against
the [baseline](../test/compat/testdata/api/v1.txt) and exercise a
[separate Go host](../test/compat/testdata/host_test.go). Review changes
under each module's policy before updating the baseline. This comparison
cannot detect behavioral regressions.

To run the host alone, use `bash test/compat/host.sh`. It creates a temporary module with
a local replacement and runs under the race detector. The host checks a
pinned loopback exchange, allocation cleanup and renewal on a second TURN
endpoint, worker and view limits, and backpressure with a stalled fetcher.
The [root tests](../api_test.go) also cover representative signatures and
[peer validation](../dialer_test.go).

These are maintainer tests against the checkout. Third-party integration
review, published-module verification and host memory measurements require
separate evidence.

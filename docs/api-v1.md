# Go API review for TurnRelay Core v1

**Unreleased proposal.** This review describes the development tree and
the interface proposed for host applications. The API freeze and independent
integration review are still pending. See [migration](migration.md) for
0.x changes and [protocol](protocol.md) for wire formats.

## What a host can depend on

Import `github.com/romanrublev/turnrelay` for one UDP peer per session.
The host owns routing, identity checks, limits on concurrent sessions and
their lifetime. The TURN server relays packets to a compatible paired node.

| Import relative to the module | Proposed scope |
| --- | --- |
| Root, `provider`, `provider/static` | Host API for fixed-peer sessions, credential callbacks and the static fetcher. Use keyed struct literals to allow new optional fields. |
| `obfs.Mode`, `mux.ErrDatagramSize`, `mux.ErrReservedFrame` | Part of the host contract through the root mode alias and observable write errors. Compare errors with `errors.Is`. |
| Other `obfs` and `mux` exports, `relay`, `credpool`, `exit` | Importable implementation and peer APIs. Direct use requires a separate compatibility review before freeze. The optional exit protocol uses sing metadata and has its own limits. |
| `obfs/obfstest`, `relay/turntest` | Development fixtures. Keep out of production hosts. |

The [consumer checks](../api_test.go) compile representative host signatures
and exercise a session. They cannot detect every breaking change to exported
Go declarations. Treat **all** public packages in a tagged module as a
compatibility responsibility. Before tagging, decide which lower-level
APIs to maintain, move behind `internal` or version separately. Moving
packages later can break host imports, including paired-node builds.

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

## Configuration and callbacks

`Connections` defaults to one when zero and supports 1–60 workers.
The default mode is `ModeSRTP`. `ModeDTLS` is legacy. `ModeWrap` requires
a 32-byte `WrapKey` or derives it from a nonempty `Password`.
A nonempty `Password` also enables session authentication in every mode.
`ServerFingerprint` takes the raw 32-byte SHA-256 digest of the peer's
DTLS leaf certificate. Leaving it empty disables pinning. See the
[security model](../SECURITY.md) for peer verification.

Choose exactly one source of authorized TURN credentials.

- **Static**. Leave `Provider` empty or use `ProviderStatic`. Supply
  `TURNServer` as host and nonzero numeric port, plus `TURNUsername` and
  `TURNPassword`. Leave `Sources` and `Fetcher` unset.
- **Host callback**. Supply a `provider.Fetcher` with signature
  `func(context.Context, string) (provider.Credential, error)`. Leave
  `Provider` and the three static fields empty. `Sources` holds opaque nonempty IDs and
  defaults to a single ID, `"default"`. Slots select IDs on demand.
  Multiple workers can share one credential. Extra IDs do not guarantee
  failover or a call per ID.

Return a `provider.Credential` with a username, password and a nonempty,
immutable list of usable `host:port` endpoints in `Relays`. Set `Link` to the
source ID. `FetchedAt` defaults to fetch completion. Return or wrap
`provider.ErrRateLimited` to pause new fetches for that pool. Existing
usable slots may still serve workers. See `Stats().RefreshPausedUntil`.

`TURNUDP` defaults to true. False selects TCP to TURN only.
`Config.DialContext` receives `"udp"` or `"tcp"` and the resolved relay
IP and port. DNS resolution precedes the hook. Return a connected socket
and transfer ownership to the session. The UDP socket must preserve
datagrams. Fetch and dial callbacks must honor cancellation. Hosts can
share a fetcher across sessions and dials can overlap within one session.
Make callbacks concurrency-safe. Keep `Logf` fast. Avoid calling Close from worker
callbacks because it waits for those workers. Keep errors and log arguments
free of credentials, source IDs and tokens. Logs can include relay addresses.

## Findings before freeze

- **Corrected in this tree.** Dial errors could expose a typed nil through
  `net.Conn`. IPv4-mapped peers could select a different network family at
  acquisition and TURN allocation. [Regression tests](../dialer_test.go)
  cover nil results, canonical addresses, family selection and zones.
- **Credential lifetime needs an integrator decision.** The current root
  pool permits new leases until 7 h 30 min after `FetchedAt` (8 h TTL
  minus a 30 min margin), subject to failure handling. It has no per-result
  expiry or proactive refresh guarantee. Successful callback results are
  trusted and a malformed relay list can be cached. Validate results before
  returning them. Hosts with shorter lifetimes should plan session renewal
  or agree on an expiry API before relying on this policy.
- **Version adapters independently.** [Xray](../xray/README.md) is
  experimental, accepts an unscoped UDP peer and needs a fresh packet pipe
  per flow. [sing-box](../singbox/README.md) registers a Go outbound with
  static credentials. Its default fixed-peer mode shares one Dialer per
  outbound. Optional exit mode requires a session password and a hex
  certificate pin. Neither module is part of the root API freeze.

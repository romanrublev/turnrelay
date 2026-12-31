# Migrating a Go host from 0.x

[Overview](../README.md) · [Xray](../xray/README.md) · [sing-box](../singbox/README.md)

Keep 0.x configurations and binaries until the paired endpoints pass an
exchange test. The [last published client sources](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta)
contain the CLI, desktop client, tray, provider integration, installation
scripts and Homebrew packaging. v1 distributes the transport as a Go library.

## Keep the existing client

Homebrew stays pinned to
[`v0.7.0-beta`](https://github.com/romanrublev/turnrelay/tree/06f8b98f8648852f3638b12067bc6e95a06444ac).
Use the versioned package. Older formulas that build `--HEAD` expect
`main/app`, which is absent from the library tree.

## Install the release

From your host module, install the published Core and only the adapter you use.
Remove any local TurnRelay replacements first, including workspace overrides.

```sh
go get github.com/romanrublev/turnrelay@v1.2.1
# Optional sing-box adapter
go get github.com/romanrublev/turnrelay/singbox@v1.1.0
# Optional experimental adapter for Xray-core v26.12.31
go get github.com/romanrublev/turnrelay/xray@v0.3.0
```

Both adapters still require Core v1.2.0. For the [macOS UDP fix](release-notes-v1.2.1.md),
run the first command in the exit server's Go module and rebuild the server.
Check the selected version with `go list -m github.com/romanrublev/turnrelay`.

## Upgrade the Xray adapter

For Xray-core v26.12.31, install `xray/v0.3.0` as shown above.
The [session API changed](https://github.com/XTLS/Xray-core/pull/7830).
If you construct a dispatch context yourself, pass a single
`*session.Outbound` to `session.ContextWithOutbound`. The usual
`core.Dial` and handler registration calls stay the same.

`xray/v0.2.1` targets Xray-core v26.12.22. Replace the old
`GetFeature` lookup with [`v.Outbound.AddHandler(ctx, handler)`](../xray/README.md#register-a-handler).
If you call `Handler.Dispatch` directly, pass `*buf.Link` from
`github.com/xtls/xray-core/common/buf` in place of `*transport.Link`.
The adapter selects TurnRelay Core v1.2.0.

For hosts staying on Xray-core v26.11.9, keep
[`xray/v0.1.2` and its registration code](https://github.com/romanrublev/turnrelay/tree/xray/v0.1.2/xray).
To roll back, restore your previous host code, `go.mod` and `go.sum`
together so the Xray and adapter versions match.

## Build locally

For development against a checkout, set `root` to its absolute path.
Run these commands from your host module, selecting the adapter you use.

```sh
module=github.com/romanrublev/turnrelay
adapter=xray
go mod edit -replace="$module=$root" -replace="$module/$adapter=$root/$adapter"
go get "$module/$adapter@v0.0.0"
```

The adapter version above is a local placeholder. Both adapters require
the core at `v1.2.0`. Set both replacements in the host so the adapter
and core come from the same checkout. Use `adapter=singbox`
for sing-box. For the core alone, set only the root replacement and run
`go get "$module@v1.2.1"` in the host.

## Build the host

After adding the imports and [Xray registration](../xray/README.md)
or [sing-box registration](../singbox/README.md) to your host, update
its module graph. The Xray example imports both the adapter and the core
directly. Fetching the adapter alone can leave required modules missing.

```sh
go mod tidy
go build -mod=readonly ./...
```

`make consumers` tests the local modules in three fresh hosts through a
temporary file proxy. [`make release-check`](release-v1.md#prepare-local-manifests)
tests the candidate Core alone and with each published adapter. Each host
requires Core directly without a local replacement. Neither command
publishes modules. See the [compatibility matrix](compatibility.md).

## Change the host

| 0.x | v1 |
| --- | --- |
| Call links, provider-specific login and captcha flags | Static TURN credentials or a host-supplied `provider.Fetcher` with optional source IDs in `Config.Sources`. Use a source authorized for this relay. |
| 30 workers by default | One per session. Set `Connections` explicitly for a pool, up to 60. Limit the number of sessions in the host. |
| `M.Socksaddr` in the core | `netip.AddrPort` in `DialContext` and `ListenPacket`. The optional exit API retains sing metadata. |
| Multiple readers of one shared queue | Only one active view per Dialer. A second returns `ErrInUse`. Closing the view releases it. Already queued datagrams still belong to that session. |
| Destination silently ignored | Use the configured peer or zero on acquisition. Every `WriteTo` must specify the peer as a UDP address. Mismatch returns `ErrPeer`. |
| Interrupt a read by clearing the deadline | Clearing or extending a deadline keeps pending I/O alive. Set it to the current time to interrupt, or close the view. |
| Unpinned sing-box exit profile | Persist the server certificate. Verify its SHA-256 out of band and supply 64 hexadecimal digits in `server_fingerprint`. Profiles without the pin fail explicitly. |

Use `OpenPacket(ctx, cfg)` for a dedicated flow. The context owns the session,
including setup. Closing its returned socket closes the pool. For manual
control, construct a Dialer with `New`, call `Start(ctx)`, then
`WaitReady(ctx, 1)` before opening a view. Closing the view alone keeps the
manual pool alive. Call `Dialer.Close` at shutdown. Repeated starts are
idempotent until close. Construct a new Dialer after close.

Readiness means a worker sent its initial control frames. Require an actual
reply to verify the remote application. `Stats` reports active and connecting
workers, restarts, credential slots and the latest error. A host-supplied
fetcher must honor cancellation and omit secrets from errors. Return
`provider.ErrRateLimited` to pause refresh attempts. A network change can
be reported via `Handover`.

For temporary credentials in Core v1.2.0, see [HTTPS and WebRTC
sources](providers.md). [Migrating from VK Calls](vk-calls.md) describes the
boundary between call authentication and TURN credentials.

## TCP setup and cancellation

The optional exit client now honors cancellation while waiting for a setup
slot, opening a stream and writing the destination header. At most 32 setup
and cleanup workers run per client. Established streams use no slots.
Canceling one dial leaves the shared session and UDP associations intact.

smux has no per-open cancellation. A stalled SYN or FIN can retain a slot
until its own timeout or client shutdown. An unclaimed stream is closed by
its worker. Bytes already handed to the transport cannot be withdrawn.
A canceled dial is not proof that the peer never received the request.

## Packet contract

The fixed-peer payload budget is 1–1400 bytes. The local Pion TURN server
discards frames of 1600 bytes and above. The budget leaves room for TURN
indications, padding and the largest supported wrapper. Actual network MTU
can be lower. The prefixes `ff 47 52 50`, `ff 50 4e 47` and `ff 41 55 54`
belong to mux control frames. Encode application data separately if it can
start with one of those sequences. A write that collides returns
`mux.ErrReservedFrame`.

For the optional exit protocol, UDP payloads fit up to 1377 bytes for IPv4,
1365 for IPv6 or 1380 minus the domain length in bytes. Larger frames fail
before entering the queue. The on-wire fields remain unchanged. Test a
matching pair first. `make mixed` exercises both directions with 0.7.0-beta and the current
checkout. It requires the legacy commit in the local Git history. The check
covers only fixed-peer UDP on loopback with Pion TURN, SRTP, a pinned
certificate and mux authentication. It does not cover exit framing,
VPNRouter binaries or an installed CLI.

At 4096 active outgoing UDP flows per sequencer, new client flows return a
capacity error. New server reply flows can lose datagrams until idle cleanup
frees a slot. Existing counters continue. Association IDs and the number of
tracked sequences are different limits. Use separate host-level limits on
open sockets and memory.

## Roll back to 0.x

1. Before switching versions, preserve the last working pair of binaries,
   host source revision, module files, profile, peer certificate and
   fingerprint in private storage. Record the original worker count and
   transport mode. Never commit credentials or private keys.
2. Stage a matching pair on loopback. Keep the known-good pair available
   until the candidate can send, receive and reconnect. If the check
   fails, stop new sessions, drain or close the affected flows and stop
   the new host before reusing its ports.
3. Restore the **whole** previous host and its matching peer, including
   the original profile and certificate. For an embedded Go application,
   restore the old source and module lock files together. Changing the
   root module version alone leaves v1 call sites and adapter imports.
   The 0.x release does not provide the new Xray adapter.
4. Verify the certificate fingerprint out of band. Reopen one session,
   exchange a known datagram in both directions, check reconnect and close,
   then restore normal traffic. Keep the failed configuration separate
   until the cause is understood. Do not remove certificate checks to make
   an old profile work.

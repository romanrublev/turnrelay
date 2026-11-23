# Migrating a Go host from 0.x

[Overview](../README.md) · [Xray](../xray/README.md) · [sing-box](../singbox/README.md)

Keep 0.x configurations and binaries until the paired endpoints pass an
exchange test. The [last published client sources](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta)
contain the CLI, desktop client, tray, provider integration, installation
scripts and Homebrew packaging. v1 develops the transport as a library.

## Before merging v1 into main

The separate tap's `homebrew-turnrelay/Formula/turnrelay.rb` builds `app/`
from `main` for `brew install --HEAD`. That directory leaves the repository
in v1. Before merging, retire the formula's `--HEAD` option or pin its
source build to a legacy 0.x revision that still contains the CLI.
The versioned 0.7.0-beta Apple Silicon archive is a separate install path.

## Build locally

The root import path stays `github.com/romanrublev/turnrelay`. The two
adapters are separate modules. From an existing host module, with `root` set
to the absolute directory of this checkout, select the adapter you use.

```sh
module=github.com/romanrublev/turnrelay
adapter=xray
go mod edit -replace="$module=$root" -replace="$module/$adapter=$root/$adapter"
go get "$module/$adapter@v0.0.0"
```

The version above is a local placeholder. An adapter's own replace directive is
ignored when imported. `make consumers` packages all three modules using a
temporary file proxy, then runs the adapter tests from two fresh hosts.
This tests packaging locally. No v1 artifacts are on a public module proxy.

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

## Before freezing the exit API

Resolve cancellation during TCP stream setup in `exit.Client.DialContext`.
It checks for cancellation before acquiring a session. The underlying
`smux.Session.OpenStream` takes no context, so cancellation or deadline
expiry cannot interrupt a blocked open. Only after the stream opens does
the client apply the caller's deadline to the destination header write.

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
matching pair first. Older VPNRouter binaries and mixed 0.x/v1 pairs have
not been certified.

At 4096 active outgoing UDP flows per sequencer, new client flows return a
capacity error. New server reply flows can lose datagrams until idle cleanup
frees a slot. Existing counters continue. Association IDs and the number of
tracked sequences are different limits. Use separate host-level limits on
open sockets and memory.

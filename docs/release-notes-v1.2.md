# TurnRelay Core v1.2.0

[Русский](release-notes-v1.2.ru.md) · [Go API](api-v1.md) · [Compatibility](compatibility.md)

A Go application can now renew temporary TURN credentials without reopening
its packet socket. If the issuer rate-limits a renewal, the session can keep
using its current allocation until expiry and then try a backup source.
The application chooses which issuers and relay endpoints to trust.

## Install Core

Use Go 1.27 or later in your host module.

```sh
go get github.com/romanrublev/turnrelay@v1.2.0
```

[Configure credential sources](providers.md) with `provider.NewManager`.
Use `provider/httpturn` to request credentials over HTTPS or `provider/ice`
to select TURN URLs from a WebRTC ICE server supplied by your application.
[VK Calls login](vk-calls.md) remains outside Core.

## Upgrading from v1.1.0

1. Name the fields in Go literals for `provider.Credential`,
   `turnrelay.TURNEndpoint` and `mux.ServerOptions`. Adding fields can break
   positional literals. Static credentials still work. Leave `ExpiresAt`
   zero to retain the previous cache policy.
2. Keep issuer selection, relay allowlists, secrets and request cancellation
   in your application. Core rejects a route that conflicts with
   `Credential.RequiredTransport`. For ordered fallback, list routes in
   `Config.TURNFallbacks` and set `TURNEndpoint.Source` on each dynamic
   route. Multiple names in `Config.Sources` share a pool without setting
   the order of failover.
3. Verify a fresh application reply after renewal. Datagrams can be lost
   during reconnection. With one worker and a backup route, the client can
   skip the randomized handover delay on expiry. Enable
   [`mux.ServerOptions.SinglePath`](api-v1.md#single-worker-listeners)
   only if every session on that listener uses one worker.
4. Before rolling back, restore your previous credential source and remove
   options that require the new host callback. Test that configuration
   with the previous module versions.

## Embedded engines

The adapters have separate release schedules. The planned `xray/v0.2.1`
updates the Core dependency. The existing Go handler already accepts host
configuration. The planned `singbox/v1.1.0` adds `RegisterOutboundWithFetcher`
alongside static registration. We tested the integrations with Xray-core
v26.12.22 and sing-box v1.14.10.

[The mKCP example](../examples/xray-dynamic/) uses the experimental paired
FinalMask on both ends. Stock Xray and sing-box binaries cannot load a Go
callback from JSON. The host must provide authorized credentials.

## Validation scope

In the [two-container tests](../experiments/xray-finalmask/ROTATION.md),
one allocation remained live after a baseline trial. UDP shutdown now
gives Pion time to retry a lost release within the existing 250 ms budget.
All 12 follow-up trials preserved the stream and released both allocations.

In one low-volume WAN trial, the client switched accounts on a single UDP
endpoint. The first verified backup echo arrived 737 ms after expiry.
[Loopback tests](../experiments/xray-finalmask/PROVIDERS.md) also covered
TCP and TLS. These results do not establish WAN reliability. No 24-hour
result is available for this release.

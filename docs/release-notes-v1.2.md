# TurnRelay Core v1.2.0 · local release candidate

**Unpublished.** These are the targets in [versions.json](../release/versions.json).
Use the checkout for the [credential examples](providers.md). Installation
commands in the main README refer to the published versions.

| Target | Changes for embedded Go hosts |
| --- | --- |
| Core `v1.2.0` | Select a credential source by name, adapt an HTTPS or WebRTC ICE response, renew expiring leases and switch to a backup. |
| `xray/v0.2.1` | Update the Core dependency in the staged adapter. The existing Go handler already accepts host configuration. Tested with Xray-core v26.12.22. |
| `singbox/v1.1.0` | Register a host credential callback with `RegisterOutboundWithFetcher`. Existing static registration stays available. Tested with sing-box v1.14.10. |

## Upgrading an application

1. Use keyed literals for `provider.Credential`, `turnrelay.TURNEndpoint`
   and `mux.ServerOptions`. Positional literals can break when fields are
   added. Static credentials and zero expiry retain the existing policy.
2. Keep the issuer, endpoint allowlist, secrets and cancellation policy in
   the host. A source may require a specific transport. Check the planned
   route against `RequiredTransport`. Use `TURNEndpoint.Source` for ordered
   fallback. Several source names in one pool do not set failover order.
3. Check a fresh application reply after renewal. The socket stays open,
   but datagrams can be lost. An active single worker can skip the randomized
   handover delay on expiry with a backup route. The optional server setting
   [SinglePath](api-v1.md#single-worker-listeners) is for listeners where
   every session has one worker. Keep the default for mixed clients.
4. Verify rollback with the last published modules and a compatible
   configuration. Remove options that require the new host callback and
   restore the previous credential source before downgrading.

[The mKCP example](../examples/xray-dynamic/) embeds the experimental
paired FinalMask. Stock Xray and sing-box binaries cannot load a Go
callback from JSON. The host must provide authorized credentials.
[VK Calls login](vk-calls.md) is outside this release.

## Validation scope

The [rotation report](../experiments/xray-finalmask/ROTATION.md) records
the initial cleanup failure, the revised two-container tests and one
low-volume WAN account change. The WAN trial used one UDP endpoint.
The [loopback matrix](../experiments/xray-finalmask/PROVIDERS.md) includes
TCP and TLS. No 24-hour run or public proxy check is claimed for this build.

Follow the [release checklist](release-v1.md) to stage the three manifests.
The candidate and final version checks use a temporary module proxy. The
committed adapter manifests still reference Core v1.1.0 until the new
Core is published and its checksums can be verified.

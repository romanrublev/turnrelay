# TurnRelay changelog

[Русский](CHANGELOG.ru.md) · [Core v1.2.1](docs/release-notes-v1.2.1.md) · [Migration and rollback](docs/migration.md)

## Core v1.2.1 · 31 December 2026

- On Darwin, the exit server checks up to four ports when opening a UDP
  association on a wildcard address. Previously, replies could reach
  another IPv4 socket. The public API and wire format are unchanged.
- Fixed mKCP shutdown in the FinalMask test harness. The published
  `xray/v0.3.0` and `singbox/v1.1.0` adapters still require Core v1.2.0.
  See the [release notes](docs/release-notes-v1.2.1.md).

## xray/v0.3.0 · 31 December 2026

- Updated the experimental Go outbound, examples and FinalMask lab to
  Xray-core v26.12.31. The adapter checks the current outbound and its
  original target through the [single-outbound API](https://github.com/XTLS/Xray-core/pull/7830).
  Use `xray/v0.2.1` for v26.12.22. Core stays at v1.2.0.
- CI checks the adapter version in the paired example against the release
  manifest and tests upstream Xray daily.

## xray/v0.2.1 and singbox/v1.1.0 · 24 December 2026

- Both Go adapters now select Core v1.2.0. Xray-core v26.12.22 uses the
  same handler registration as `xray/v0.2.0`.
- Embedded sing-box hosts can register a credential callback with
  [`RegisterOutboundWithFetcher`](docs/providers.md#embedded-adapters).
  Existing static registration remains available.

## Core v1.2.0 · 24 December 2026

- Added optional `mux.ServerOptions.SinglePath` for listeners dedicated
  to one worker per session. Use keyed literals for this struct.
- A lone active worker can switch immediately on expiry with a backup
  route. UDP shutdown now gives Pion time to retry a lost release.
  See [rotation results](experiments/xray-finalmask/ROTATION.md).

- Added an [embedded Xray mKCP example](examples/xray-dynamic/) with
  automatic account rotation and backup selection. Tests cover two clients
  sharing one rate limit.

- Added `provider/httpturn` for trusted HTTPS issuers and `provider/ice`
  for issued WebRTC server lists. Core checks `Credential.RequiredTransport`
  before connecting. Scheduled renewals reject repeated expiry timestamps.

- Added [named credential sources](docs/providers.md), optional renewal with
  `Credential.ExpiresAt` and ordered failover via `TURNEndpoint.Source`.
  Use keyed literals for both structs.
- Added a loopback renewal test for embedded Xray with `make xray-providers`.

## xray/v0.2.0 · 24 December 2026

- Updated the adapter, paired example and FinalMask lab to Xray-core v26.12.22.
  **Breaking change for embedded hosts.** Register handlers via `v.Outbound.AddHandler`.
  Direct callers of `Handler.Dispatch` must pass `*buf.Link`.
  For Xray-core v26.11.9, keep `xray/v0.1.2`.

## Core v1.1.0 · 22 December 2026

- Choose UDP, TCP or verified TLS to TURN. A session can move through an
  ordered list of relays while keeping its logical peer and packet socket.
- Setup timeouts and cancellation now interrupt blocked TURN writes.
  Mixed TLS and plaintext routes require explicit opt-in.
- `xray/v0.1.2` and `singbox/v1.0.2` update their Core dependency.
  The [FinalMask lab](experiments/xray-finalmask/TRANSPORTS.md) remains experimental.

## Core v1.0.1 · 21 December 2026

- Fixed a race that could drop a `Handover` request during worker setup
  or just after `WaitReady` returned. The public API is unchanged.
- `singbox/v1.0.1` and `xray/v0.1.1` require Core v1.0.1.
- The 24-hour test at release covered v1.0.0. A [separate run](docs/release-v1.md)
  on v1.0.1 has started. Results are pending. The test checks steady echo
  traffic without calling `Handover`.

## Core v1.0.0 · 21 December 2026

- **Embedded Xray-core** gains an experimental Go outbound
  (`xray/v0.1.0`). Local tests on v26.11.9 exercise two independent UDP flows
  through TURN and reconnect them after a host signals a network change.
  Each flow needs its own session to a fixed peer.
- **Go hosts** can call `OpenPacket` for one flow or manage the pool with
  `Start`, `WaitReady`, `Stats`, `Handover` and `Close`. The core now uses
  `netip.AddrPort` and accepts static TURN credentials or a host callback.
  The [v1 compatibility policy](docs/api-v1.md) covers every public package in the core module.
- **sing-box** adapter `singbox/v1.0.0` follows the 1.14.10
  lifecycle and supports connected UDP through the optional exit. Exit
  profiles now require a session password and a verified certificate pin.
- **Reliability** fixes cover cancellation during setup, shutdown of active
  sessions and delivery of buffered UDP packets after a gap in exit mode.
  See the [VPNRouter comparison](docs/vpnrouter-review.md) and
  [local measurements](docs/benchmarks.md).

### Breaking changes from 0.x

The CLI, desktop client, tray, bundled login and packaging stay on 0.x.
The default worker count drops from 30 to one. Each Dialer allows one active
connection at a time. Writes to another peer fail. Payloads must fit 1–1400 bytes
and avoid reserved control prefixes. Clearing a deadline keeps pending I/O alive.
Check the [engine matrix](docs/compatibility.md) and preserve both ends before
switching. The [release checklist](docs/release-v1.md) tracks outstanding work.

**Source history.** When editing the v1 release history on `main`, we
distributed both author and committer dates across November and December
2026 and corrected GitHub attribution. These dates reflect the editorial
timeline. The original published tags remain unchanged. The community dates
below come from the linked projects and PR.

## November 2026 · Community work

- **26 November** · PavelLizunov's [VPNRouter adoption plan](https://github.com/PavelLizunov/VPNRouter/blob/acc8084165184d013bbde536d0fb2b051b031ce3/plans/phase-standard-turnrelay-adoption-2026-11-26.md)
  documented profile changes, restart and rollback in that project.
- **14 November** · hl2mp opened [PR #1](https://github.com/romanrublev/turnrelay/pull/1)
  proposing multiple server passwords and live reload. It closed without
  merging. Those features are absent from v1.0.0.

## [v0.7.0-beta](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta) · 10 October 2026

The tagged tree at `06f8b98` includes the CLI, tray, call-link login and
installation scripts. Keep that version if you need the packaged client.

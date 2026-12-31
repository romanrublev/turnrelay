# TurnRelay Core v1 compatibility

[API contract](api-v1.md) · [Migration and rollback](migration.md) · [Release checks](release-v1.md)

**Xray adapter checked locally on 2026-12-31.** Versions identify specific test inputs.
Use Go 1.27 and a C compiler for the race detector. The core and adapters
have [separate versions](../release/versions.json). Applications import
and register the adapter in Go. Stock Xray-core and sing-box binaries
cannot load these adapters from JSON.

Each fixed-peer session carries UDP to one compatible TurnRelay node.
The application signals network changes with `Dialer.Handover`. The call
returns without waiting for reconnection. Verify a fresh application reply.

[Core v1.2.0](release-notes-v1.2.md) supports [temporary TURN credentials](providers.md).
Both [xray/v0.3.0 for Xray-core v26.12.31 and singbox/v1.1.0](migration.md#install-the-release)
require this version. To pick up the UDP port fix on Darwin, select
[Core v1.2.1](release-notes-v1.2.1.md) explicitly in the exit server module.
For Xray-core v26.12.22, `xray/v0.2.1` selects Core v1.2.0. Hosts on
`xray/v0.2.0` can select Core v1.2.0 explicitly. For sing-box v1.14.10,
the host callback requires `singbox/v1.1.0` or later.
Run `make xray-providers` for embedded UDP renewal and
`make xray-mkcp-providers` for the separate paired mKCP lab.
[Docker and WAN results](../experiments/xray-finalmask/ROTATION.md)
cover single-worker UDP rotation only.

## Engine matrix

| Host and revision | What the check exercises | Boundary |
| --- | --- | --- |
| [Xray-core v26.12.31](../xray/go.mod) · `b1ed35bdafa1` | `make xray` dispatches UDP through an embedded instance and local Pion TURN. Two independent links reconnect after the host signals a TURN restart. Removing the tagged handler closes its flows. | Experimental `xray/v0.3.0`. One fixed peer, separate socket per flow. No stock JSON registration or TCP forwarding. |
| [Xray-core snapshot](../test/compat/check.sh) · `dac0d69edc43` | `make xray-main` repeats vet and race tests on the same adapter source with the local core. | First snapshot with the new outbound API. |
| [Xray-core v26.12.22](https://github.com/romanrublev/turnrelay/tree/xray/v0.2.1/xray) · `cb0b20ee851d` | Published `xray/v0.2.1` uses the previous session API. | Keep this adapter if your host still uses `session.OutboundsFromContext`. |
| [Xray-core v26.11.9](https://github.com/romanrublev/turnrelay/tree/xray/v0.1.2/xray) · `676eaf66f8f0` | Published `xray/v0.1.2` uses the older outbound manager and `transport.Link`. | Historical release. See [migration](migration.md) before updating the embedded host. |
| [sing-box v1.14.10](../singbox/go.mod) | `make singbox` tests static and host callback registration, lifecycle, fixed-peer UDP and optional exit TCP/UDP. `make check-latest` resolves and prints the current stable dependency in a separate host. | `singbox/v1.1.0`. Fixed-peer mode allows one active view per outbound. Exit mode requires the matching peer, session password and certificate pin. |
| [Mihomo v1.19.35](../test/compat/check.sh) | `make mihomo` links the core and exit packages alongside Mihomo's outbound package. | Build check only. No outbound or traffic test. |

See the [Xray design](xray.md) for the public registration interface, allocation
budget and the [Xray discussion #7718](https://github.com/XTLS/Xray-core/discussions/7718). Upstream
acceptance is independent of the core release.

## Xray adapter v0.3.0 checks on 2026-12-31

On macOS arm64 with Go 1.27.2 the adapter passed ten consecutive runs
with the race detector. Both the pinned release and `make xray-main`
passed the credential renewal test with the local Core. `make xray-tip`
resolved to `b1ed35bdafa1`. The two-flow restart example, mKCP provider
tests and five local transport combinations passed on loopback.
Three race-enabled runs passed on Linux arm64 with Go 1.27.5 in a
network-isolated container. Linux amd64 coverage was limited to compilation.
Earlier WAN measurements refer to other revisions.

## Xray adapter v0.2.0 checks on 2026-12-24

The v26.12.22 adapter suite passed three times with the race detector
on macOS arm64 (Go 1.27.2) and Linux arm64 (Go 1.27.5, isolated container).
Linux amd64 coverage was limited to compiling the test binary.
Upstream `main` resolved to the release commit `cb0b20ee851d` for
`make xray-tip`. The [transport trials](../experiments/xray-finalmask/TRANSPORTS.md#loopback-compatibility)
used local TURN servers. The earlier WAN results cover a different revision.

## Xray example modules

Run these commands at the repository root. The paired, dynamic and FinalMask
examples use separate Go modules pinned to Xray-core v26.12.31.

| Command | Scope | Limit |
| --- | --- | --- |
| [`make xray-paired`](../examples/xray-paired/README.md) | Two independent UDP flows exchange packets across a local TURN restart with explicit handover. | The [example manifest](../examples/xray-paired/go.mod) pins published Core v1.2.0 and xray/v0.3.0. The host signals the restart. |
| [`make xray-dynamic`](../examples/xray-dynamic/README.md) | One mKCP stream across three TURN accounts, including fallback after HTTP 429. | Local Core and paired FinalMask on loopback. The issuer and relays run in the example process. |
| [`make xray-finalmask`](../experiments/xray-finalmask/README.md) | Multiple mKCP clients on one UDP FinalMask listener, explicit and automatic recovery. | The paired mask is independent of Xray's built-in TURN client and the released adapter. |
| [`make xray-transports`](../experiments/xray-finalmask/TRANSPORTS.md) | Local core with mKCP. Exercises UDP, TCP and verified TLS to TURN. | Temporary local replacement, IPv4 loopback only. |
| [`make xray-compare`](../experiments/xray-finalmask/RESULTS.md) | Five loopback scenarios on the same [PR #7532 revision](https://github.com/XTLS/Xray-core/pull/7532) `08c59e75ed22`. | Opt-in only. Compiles third-party PR code in a temporary module. |
| [`make xray-nodes`](../experiments/xray-finalmask/NODES.md) | Two isolated Docker nodes on a private bridge. The published measurements used Xray `900fb489636b`. | Opt-in Linux containers. Tests a controlled client link on one host. |

## Pinned checks and upstream changes

The [CI workflow](../.github/workflows/ci.yml) runs `make check-xray-examples`
on Ubuntu and macOS. The command compares the selected Xray version in
all three modules with the adapter, checks the paired adapter version against
`release/versions.json`, verifies the manifests, runs vet and race
tests, and runs the paired example.

For a separate check against the latest upstream code, `make xray-tip`
requires network access. It resolves the XTLS/Xray-core `main` SHA once
and tests the local outbound and FinalMask lab against that commit in
separate temporary copies. Record the printed SHA when reporting a result.
The [upstream workflow](../.github/workflows/xray-tip.yml) is scheduled
daily at 06:17 UTC.

## What to repeat on the release revision

| Scope | Command and expected evidence |
| --- | --- |
| macOS arm64 and Linux arm64 | `make check xray-main` checks the core and both adapters, including race detection, and the earlier Xray snapshot. Record OS, architecture, toolchain and commit for each run. |
| Fresh Go consumers | `make release-check` tests the local Core alone and with each published adapter. Inspect selected versions. `make release-stage` repeats the imports and saves [only the Core manifest](release-v1.md#prepare-local-manifests) on a clean tree. |
| Legacy peers | `make mixed` exercises both directions with `v0.7.0-beta` in Git history. Scope is paired, pinned and authenticated SRTP over local TURN, excluding exit, VPNRouter and packaged clients. |
| Independent implementation | `make integration` uses Docker, coturn, WireGuard and a separate peer. Verify the HTTP reply and four connections in one group. |
| Impaired link | `make impairment` expects 95 replies to 100 requests with five deliberate drops on each local relay. Record the first verified reply after explicit handover. |
| Stability | [Measurements](benchmarks.md) and [sampling instructions](release-v1.md) describe the 24-hour check. Earlier runs do not establish 24-hour stability on v1.2.1. |

Local checks do not establish WAN performance, independent host coverage,
compatibility with future engine releases or public proxy availability.

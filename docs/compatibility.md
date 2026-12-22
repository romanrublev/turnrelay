# TurnRelay Core v1.0.1 compatibility

[API contract](api-v1.md) · [Migration and rollback](migration.md) · [Release checks](release-v1.md)

**Local checks, 2026-12-21.** Versions identify specific test inputs.
Use Go 1.27 and a C compiler for the race detector. The core and adapters
have [separate versions](../release/versions.json). Applications import
and register the adapter in Go. Stock Xray-core and sing-box binaries
cannot load these adapters from JSON.

Each fixed-peer session carries UDP to one compatible TurnRelay node.
The application signals network changes with `Dialer.Handover`. The call
returns without waiting for reconnection. Verify a fresh application reply.

## Engine matrix

| Host and revision | What the check exercises | Boundary |
| --- | --- | --- |
| [Xray-core v26.11.9](../xray/go.mod) · `676eaf66f8f0` | `make xray` dispatches UDP through an embedded instance and local Pion TURN. Two independent links reconnect after the host signals a TURN restart. | Experimental `xray/v0.1.1`. One fixed peer, separate socket per flow. No stock JSON registration or TCP. Automatic outage detection was not tested. |
| [Xray-core snapshot](../xray/compat/900fb489636b.patch) · `900fb489636b` | `make xray-main` repeats vet and race tests on a temporary copy with changes to the outbound manager and link types. | The patch applies to our adapter only. This snapshot requires that patch. The command pins a commit and does not track a moving branch. |
| [sing-box v1.14.10](../singbox/go.mod) | `make singbox` tests registration, lifecycle, fixed-peer UDP and optional exit TCP/UDP. `make check-latest` resolves and prints the current stable dependency in a separate host. | `singbox/v1.0.1`. Fixed-peer mode allows one active view per outbound. Exit mode requires the matching peer, session password and certificate pin. |
| [Mihomo v1.19.35](../test/compat/check.sh) | `make mihomo` links the core and exit packages alongside Mihomo's outbound package. | Build check only. No outbound or traffic test. |

See the [Xray design](xray.md) for the public registration interface, allocation
budget and the [Xray discussion #7718](https://github.com/XTLS/Xray-core/discussions/7718). Upstream
acceptance is independent of the core release.

## Standalone Xray modules

Run these commands at the repository root. `make xray-paired` and
`make xray-finalmask` use loopback and separate Go modules so each can
pin its own Xray revision.

| Command | Scope | Limit |
| --- | --- | --- |
| [`make xray-paired`](../examples/xray-paired/README.md) | Xray v26.11.9, Core v1.0.1 and `xray/v0.1.1`. Two independent UDP flows exchange packets across a local TURN restart with explicit handover. | Uses the published modules. Run `make xray` to test adapter changes in the checkout. |
| [`make xray-finalmask`](../experiments/xray-finalmask/README.md) | Multiple mKCP clients on one UDP FinalMask listener, explicit and automatic recovery on Xray `900fb489636b`. | Separate experiment. It does not add FinalMask support to the released adapter or stock JSON. |
| [`make xray-transports`](../experiments/xray-finalmask/TRANSPORTS.md) | Local core with mKCP on Xray `900fb489636b`. Exercises UDP, TCP and verified TLS to TURN. | Unreleased. Temporary local replacement, IPv4 loopback only. |
| [`make xray-compare`](../experiments/xray-finalmask/RESULTS.md) | Five loopback scenarios on the same [PR #7532 revision](https://github.com/XTLS/Xray-core/pull/7532) `08c59e75ed22`. | Opt-in only. Compiles third-party PR code in a temporary module. |
| [`make xray-nodes`](../experiments/xray-finalmask/NODES.md) | Two isolated Docker nodes on a private bridge, Xray `900fb489636b`. | Opt-in Linux containers. Tests a controlled client link on one host. |

## Pinned checks and upstream changes

The [CI workflow](../.github/workflows/ci.yml) runs `make check-xray-examples`
on Ubuntu and macOS with the two pinned Xray revisions. The command checks
both module manifests, runs vet and race tests, and runs the paired example.

For a separate check against the latest upstream code, `make xray-tip`
requires network access. It resolves the XTLS/Xray-core `main` SHA once
and tests the local outbound and FinalMask lab against that commit in
separate temporary copies. Only the outbound copy gets the
[API compatibility patch](../xray/compat/900fb489636b.patch). Record the
printed SHA when reporting a result. The [upstream workflow](../.github/workflows/xray-tip.yml)
is configured to run on Mondays at 06:17 UTC once published.

## What to repeat on the release revision

| Scope | Command and expected evidence |
| --- | --- |
| macOS arm64 and Linux arm64 | `make check xray-main` checks the core and both adapters, including race detection, and the patched Xray snapshot. Record OS, architecture, toolchain and commit for each run. |
| Fresh Go consumers | `make release-check` tests the core and each adapter through a local file proxy. Inspect selected versions. `make release-stage` repeats the rehearsal and saves the tested manifests on a clean tree. |
| Legacy peers | `make mixed` exercises both directions with `v0.7.0-beta` in Git history. Scope is paired, pinned and authenticated SRTP over local TURN, excluding exit, VPNRouter and packaged clients. |
| Independent implementation | `make integration` uses Docker, coturn, WireGuard and a separate peer. Verify the HTTP reply and four connections in one group. |
| Impaired link | `make impairment` expects 95 replies to 100 requests with five deliberate drops on each local relay. Record the first verified reply after explicit handover. |
| Stability | [Measurements](benchmarks.md) and [sampling instructions](release-v1.md) describe the 24-hour check. The separate Core v1.0.1 run has started and results are pending. The v1.0.0 run excludes the handover fix. |

Local checks do not establish WAN performance, independent host coverage,
compatibility with future engine releases or public proxy availability.

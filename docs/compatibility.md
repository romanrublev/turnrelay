# TurnRelay Core v1.0.0 compatibility

[API contract](api-v1.md) · [Migration and rollback](migration.md) · [Release checks](release-v1.md)

**Local validation, 2026-12-21.** Versions identify specific test inputs.
The [target versions](../release/versions.json) are unpublished. Use Go 1.27
and a C compiler for the race detector. Each engine adapter has its own Go
module. Applications import and register the adapter in Go.

## Engine matrix

| Host and revision | What the check exercises | Boundary |
| --- | --- | --- |
| [Xray-core v26.11.9](../xray/go.mod) · `676eaf66f8f0` | `make xray` dispatches UDP through an embedded instance and local Pion TURN. Two independent links reconnect after the host signals a TURN restart. | Experimental `xray/v0.1.0`. One fixed peer, separate socket per flow. No stock JSON registration or TCP. Automatic outage detection was not tested. |
| [Xray-core snapshot](../xray/compat/900fb489636b.patch) · `900fb489636b` | `make xray-main` repeats vet and race tests on a temporary copy with changes to the outbound manager and link types. | The patch applies to our adapter only. This snapshot requires that patch. The command pins a commit and does not track a moving branch. |
| [sing-box v1.14.10](../singbox/go.mod) | `make singbox` tests registration, lifecycle, fixed-peer UDP and optional exit TCP/UDP. `make check-latest` resolves and prints the current stable dependency in a separate host. | Target `singbox/v1.0.0`. Fixed-peer mode allows one active view per outbound. Exit mode requires the matching peer, session password and certificate pin. |
| [Mihomo v1.19.35](../test/compat/check.sh) | `make mihomo` links the core and exit packages alongside Mihomo's outbound package. | Build check only. No outbound or traffic test. |

See the [Xray design](xray.md) for the public registration interface, allocation
budget and the [draft maintainer discussion](xray-discussion.md). Upstream
acceptance is independent of the core release.

## What to repeat on the release revision

| Scope | Command and expected evidence |
| --- | --- |
| macOS arm64 and Linux arm64 | `make check xray-main` checks the three modules, including race detection, and the patched Xray snapshot. Record OS, architecture, toolchain and commit for each run. |
| Fresh Go consumers | `make release-check` tests the core and each adapter through a local file proxy. Inspect selected versions. `make release-stage` repeats the rehearsal and saves the tested manifests on a clean tree. |
| Legacy peers | `make mixed` exercises both directions with `v0.7.0-beta` in Git history. Scope is paired, pinned and authenticated SRTP over local TURN, excluding exit, VPNRouter and packaged clients. |
| Independent implementation | `make integration` uses Docker, coturn, WireGuard and a separate peer. Verify the HTTP reply and four connections in one group. |
| Impaired link | `make impairment` expects 95 replies to 100 requests with five deliberate drops on each local relay. Record the first verified reply after explicit handover. |
| Stability | [Measurements](benchmarks.md) and [sampling instructions](release-v1.md) describe the separate 24-hour check. Match the binary to the revision. |

Local checks do not establish WAN performance, independent host coverage,
compatibility with future engine releases or public proxy availability.

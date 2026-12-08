# TurnRelay Core v1 release notes · draft

**Unreleased.** This is a migration and verification record for a candidate
library. No tags or official engine support are implied.

## Changes for hosts

Use the [fixed-peer Go API](../README.md#open-a-session) for one UDP peer.
A session uses one worker by default and has a single reader. Check the
destination, reserve the control prefixes and keep payloads within 1–1400
bytes. Bound the total number of sessions and TURN allocations in the host.
Set a context lifetime and verify a peer reply before reporting readiness.

The CLI, bundled login, tray and device packages remain in 0.x. Preserve
the old host, configuration and certificate through the transition. Follow
the [migration and rollback guide](migration.md). Verify the separate tap
has stopped building from main before merging the library.

- [Embedded Xray](xray.md) uses registration in Go. The fixed-peer adapter
  remains experimental and requires an explicit per-flow budget.
- [sing-box](../singbox/README.md) is a separate module. The exit profile
  requires a certificate pin. TCP cancellation can leave bounded cleanup
  work in progress. At the sequence tracking limit, new UDP flows can fail.
- [Reliability changes](vpnrouter-review.md) include shutdown, session
  replacement and timed delivery after gaps. UDP can lose data under burst
  load and during handover. Never infer delivery from a successful enqueue.

## Rehearse a release

Use a clean checkout with the legacy commit available. Keep output files
outside the tracked tree. Record the Git revision, toolchain and platform.

| Check | Evidence to retain |
| --- | --- |
| `make check xray-main` | Vet, race tests, module integrity, stable and development Xray runs on both platforms |
| `make mixed` | Both 0.7.0-beta ↔ v1 directions with independent binaries and a pinned peer |
| `make consumers candidate` | Module selection logs and successful tests from temporary host projects |
| `make integration impairment` | Independent coturn exchange, controlled losses and first response after handover |
| `make bench` and `make soak SOAK=24h` | Benchmark results, verified datagram count, Go heap and goroutine samples, and final exit status |
| Independent OS sampler during the soak | CPU and RSS samples for the test process |
| `make inventory` | External module versions and checksums of license and notice files for the four imports |

`make soak` reports only Go-level metrics and datagram counts. On macOS or
Linux, find the `turnrelay.test` process running `TestSoak` in a second
terminal. Set `pid` to that process's PID and log elapsed time, CPU percent
and RSS in KiB once a minute for the duration of the run.

```sh
while ps -p "$pid" -o etime=,pcpu=,rss=; do sleep 60; done > "$HOME/turnrelay-soak-os.log"
```

The candidate test edits only temporary copies. It removes both local
replacements and requires a synthetic root `v1.0.0-rc.1` from the generated
adapter manifests. It also checks the actual versions selected by Go.
These version strings exist only inside the test. The checked-in manifests
still target local development.

## Attribution review

Use [NOTICE](../NOTICE) and the original source comments as the starting point.

| Files | Evidence and review scope |
| --- | --- |
| `relay/relay.go`, `credpool/pool.go` | TURN allocation flow and credential pooling policy. Compare the attributed projects with the final code, excluding removed provider login. |
| `mux/control.go`, `obfs/srtp.go` | Group and probe formats, RTP framing. Verify the precise original repositories and notices for any reused source. |
| `obfs/wrapv1.go` | The file identifies a port from the Android implementation. Retain its origin and license information. |
| `exit/`, `mux/`, `obfs/listener.go`, `singbox/outbound.go` | VPNRouter design references and [comparison record](vpnrouter-review.md). |
| `xray/handler.go` | Public manager API. Review the [Xray license](https://github.com/XTLS/Xray-core/blob/v26.11.9/LICENSE) for the actual host build. |

The inventory uses production imports on the current platform, without
tests. A missing notice is visible as an empty map. Check nested notices,
build tags, source ancestry, bundled binaries and the final host separately.
A module-root file hash alone does not establish redistribution rights.
No license change is proposed.

## Decision before tagging

- Confirm the 24-hour test ended with a verified count and a successful
  exit. Review the full time series, including stalled intervals and growth
  after warmup. A test on an earlier revision needs an explicit diff review
  and a fresh run if production code on the exercised path changed.
- Repeat on representative hosts. Investigate sustained changes over 5%
  in p95 or throughput. Check independent integration, loss, burst capacity,
  pinning and rollback against the intended deployment.
- Review license obligations, public API and resource limits with the
  integrator. Obtain an explicit publication decision.
- When approved, verify a real candidate root import first. Replace local
  requirements in each adapter with the tested root version and remove its
  development replacement. Test fresh hosts against the real version before
  publishing each module. Root, sing-box and experimental Xray use distinct
  tag namespaces such as `v1.0.0`, `singbox/v1.0.0` and `xray/v0.1.0`.

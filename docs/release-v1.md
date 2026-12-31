# TurnRelay Core v1.2.1 release rehearsal

[Candidate notes](release-notes-v1.2.1.md) · [Go API](api-v1.md) · [Compatibility](compatibility.md)

Core v1.2.1 is a local candidate for the root Go module only. The published
`xray/v0.3.0` and `singbox/v1.1.0` adapters still require [Core v1.2.0](release-notes-v1.2.md).

No 24-hour result is available for v1.2.1. Run `TRIALS=1 RACE=1 make xray-transports`
for a separate local check of the UDP, TCP and TLS paths.
[`TestSoak`](../benchmark_test.go) checks steady loopback echoes without
calling `Handover`. The [worker tests](../mux/worker_test.go) exercise the
handover fix. Independent integrator validation and external deployments
of these versions remain unverified.

## Changes for hosts migrating from 0.x

Use the [fixed-peer Go API](../README.md#open-a-session) for one UDP peer.
A session uses one worker by default and has a single reader. Check the
destination, reserve the control prefixes and keep payloads within 1–1400
bytes. Bound the total number of sessions and TURN allocations in the host.
Set a context lifetime and verify a peer reply before reporting readiness.

The CLI, bundled login, tray and device packages remain in 0.x. Preserve
the old host, configuration and certificate through the transition. Follow
the [migration and rollback guide](migration.md).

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
| `go test -race -count=1 ./exit` on macOS | [Darwin tests](../exit/server_darwin_test.go) for occupied UDP ports, bounded retries and cancellation |
| `make check-xray-examples` | Paired example, FinalMask shutdown and provider tests on loopback |
| `make mixed` | Both 0.7.0-beta ↔ v1 directions with independent binaries and a pinned peer |
| `make consumers candidate release-check` | Module selection logs and successful tests from temporary host projects |
| `make integration impairment` | Independent coturn exchange, controlled losses and first response after handover |
| `make bench` and `make soak SOAK=24h` | Benchmark results, verified datagram count, Go heap and goroutine samples, and final exit status |
| Independent OS sampler during the soak | CPU and RSS samples for the test process |
| `make api-check` | Export comparison, pinned exchange, renewal, allocation cleanup and queue limits in a separate Go host |
| `make inventory notices` | External module versions, checksums and a local archive of license and notice files for the four imports |

`make soak` reports only Go-level metrics and datagram counts. On macOS or
Linux, find the `turnrelay.test` process running `TestSoak` in a second
terminal. Set `pid` to that process's PID and log elapsed time, CPU percent
and RSS in KiB once a minute for the duration of the run.

```sh
while ps -p "$pid" -o etime=,pcpu=,rss=; do sleep 60; done > "$HOME/turnrelay-soak-os.log"
```

## Prepare local manifests

In [versions.json](../release/versions.json), `core_only` is true and
`adapter_core` records the published dependency v1.2.0. The candidate and
release checks fetch unchanged adapter archives from the Go module cache
or the configured Go proxy. Each temporary adapter host directly requires
the new Core. The [checks](../test/compat/consumer.py) verify all three
hosts' module selections without `replace` directives.

| Command | Versions supplied by the temporary proxy |
| --- | --- |
| `make consumers` | Development mode uses local Core as v1.2.0 and local adapters as v0.0.0 |
| `make candidate` | Local Core as v1.2.1-rc.1 with the published adapters |
| `make release-check` | Local Core as v1.2.1 with the published adapters |
| `make release-stage` | Same imports as `make release-check` from a clean checkout, then export the Core manifest |

`make release-stage` saves only the root `go.mod` and a `manifest.json`
with the source revision, intended Core tag and manifest hash in
`dist/rehearsal/<commit>/`. Existing files must match. Keep the output
local. These commands create no tags and publish no modules.

## API, attribution and client handoff

The [v1 compatibility policy](api-v1.md) covers every public core package.
Review any declaration change reported by `make api-check` before updating
the baseline. The separate host tests worker limits, queue pressure and
renewal. [Process measurements](benchmarks.md#short-host-memory-check)
cover a sequential loopback workload. Confirm concurrent costs and provider
deadlines with the actual integrator.

Use the [source review](attribution.md) for the comparison revisions, original
notices and host-specific distribution steps. Run `make notices` for every
target and keep the resulting ZIP under `dist/notices/`. It records the
four production imports, not the contents of a downstream application.

The companion Homebrew tap keeps the CLI and tray on v0.7.0-beta. The two
arm64 asset digests match their pins. Both binaries have a modified-worktree
stamp. Do not claim reproducible builds from the tag alone. Review the
[rollback instructions](migration.md) before migrating a running client.

## Verify versioned imports

Review the staged Core manifest and publish only after explicit approval.
Once the public Go proxy serves the new Core tag, repeat the three imports
in fresh modules with `GOWORK=off`. Require the new Core directly in each
host, review the sums and verify the selected versions with `go list -m all`.
Leave both adapter tags unchanged. Keep the [install commands](migration.md#install-the-release)
on the published version until verification succeeds.

## Follow-up validation

- Confirm the 24-hour test ended with a verified count and a successful
  exit. Review the full time series, including stalled intervals and growth
  after warmup. A test on an earlier revision needs an explicit diff review
  and a fresh run if production code on the exercised path changed.
- Repeat on representative hosts. Investigate sustained changes over 5%
  in p95 or throughput. Check independent integration, loss, burst capacity,
  pinning and rollback against the intended deployment.
- Review license obligations, public API and resource limits with the
  integrator.

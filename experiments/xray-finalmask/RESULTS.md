# Does an mKCP stream survive a TURN restart?

On one machine, the paired mask kept the original stream across a
loopback TURN restart with either an explicit handover or an opt-in
silence timeout. Signaling the change was faster. The comparison
does not show a throughput advantage over ordinary TURN.

## One stream per run

| Path | RTT p50 / p95 / p99 (ms) | Median Mbit/s | Recovered in 10 s | Recovery p50 / p95 (ms) |
| --- | ---: | ---: | ---: | ---: |
| `direct` | 50.00 / 50.89 / 51.12 | 27.97 | — | — |
| `standard` | 99.97 / 100.41 / 100.64 | 20.95 | 0/30 | — |
| `default` | 100.00 / 100.85 / 101.03 | 20.91 | 0/30 | — |
| `explicit` | 99.98 / 100.74 / 100.94 | 20.93 | 30/30 | 399.8 / 599.6 |
| `auto` | 100.00 / 100.78 / 100.98 | 20.95 | 30/30 | 4999.0 / 5948.9 |

Each row aggregates 30 processes. RTT is a verified 64-byte application
round trip, with 480 samples per row. Percentiles use nearest rank.
Throughput is the median across 30 verified transfers. Recovery times
include successful attempts only. A timeout is a censored observation.
No verified reply arrived within 10 seconds. This does not establish
whether recovery is possible after a longer wait.

- `direct` uses ordinary mKCP over UDP. It has no relay to restart.
- `standard` uses the client TURN FinalMask from
  [XTLS/Xray-core #7532](https://github.com/XTLS/Xray-core/pull/7532)
  and an ordinary UDP listener. It preserves UDP destinations.
- `default`, `explicit` and `auto` use the same paired TurnRelay mask,
  one worker per client, a pinned SRTP exit, a password-authenticated
  mux and two-second allocation idle expiry at the exit. They differ
  only in client recovery policy. The first leaves Core v1.0.1 client
  defaults in place. The second calls `Handover` just after restart.
  The third opts into [the three-second read timeout](recovery.go).
  That timeout watches TURN socket traffic and does not prove that the
  full path is healthy.

The distinction matters for deployments. A paired exit can preserve a
session ID when a relay address changes. It adds a cooperating endpoint,
framing and an allocation per client. Ordinary TURN serves a different
routing contract. This single-stream comparison does not measure sharing
an allocation across different destinations.

## Reproduce the comparison

Use Go 1.27 on macOS or Linux. The optional target builds third-party
code from [the pinned PR revision](https://github.com/n-yarvex/Xray-core/commit/08c59e75ed2279549d6e5451899d45a15d4ab89f)
for **all five paths** in a temporary module. The runner checks the SHA
and pins module checksums. The Go cache needs that revision with origin
metadata and its dependencies. Use `GOPROXY=off` once they are cached.
The regular CI check uses the separate Xray snapshot in `go.mod`.

```sh
# From the repository root. One trial by default.
TRIALS=30 make xray-compare > results.jsonl
python3 experiments/xray-finalmask/summarize.py 30 < results.jsonl
```

Each JSON line identifies its trial and path. Rows arrive in completion
order. A timeout is a measurement. A setup, integrity or process failure
returns a nonzero status. The summary rejects incomplete and duplicate
trials. Use `RACE=1 make xray-compare` for correctness checks only.

The [runner](testdata/runner_test.go) starts a separate process per
path and trial. It serializes setup, warmup and measurement. Recovery
waits and teardown may overlap the next measurement. Each process runs
both ends and any local TURN server. The [workload](testdata/compare_test.go)
opens a stream, verifies a marker, warms up with four round trips, then
times sixteen 64-byte round trips. It sends 256 KiB each way in sequence
and divides verified payload bits by total transfer time. Xray defaults
include MTU 1350 and a 50 ms transmission interval. Application RTT
reflects that scheduling and is not a network ping.

The timer starts just before restarting TURN on the same address.
The server must show one allocation before restart and zero immediately
afterward. Success requires a fresh 64-byte round trip on the original
endpoints, one live allocation and no extra accepted stream. No
application-level redial is permitted.

## Several clients on one listener

The [scale test](multiclient_test.go) uses the normal Xray snapshot
`900fb489636b`. Five fresh processes per size opened independent clients
sequentially with TURN already ready. Open time runs from `DialKCP` through
receipt of the opening tag. Each client concurrently transfers 8 KiB up
then 8 KiB down. This short burst measures aggregate payload rate, not
sustained capacity. The second round replaces only the first client's
allocation. All peers must exchange distinct tagged data. The test stops
mux input before terminating conversations to avoid accepting late ACKs
as fresh streams.

| Clients | Open p50 / p95 (ms) | Aggregate Mbit/s | Second round (ms) | CPU (ms) | Peak RSS (MiB) | Goroutines ready | Allocations ready → after handover → closed |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 0.258 / 0.560 | 1.29 | 950 | 40 | 20.7 | 36 | 1 → 1 → 0 |
| 10 | 0.249 / 0.452 | 13.04 | 719 | 150 | 31.6 | 279 | 10 → 10 → 0 |
| 50 | 0.201 / 0.363 | 65.20 | 712 | 430 | 80.0 | 1332 | 50 → 50 → 0 |

Open percentiles pool individual connections. Other columns use run
medians or exact allocation counts. CPU is user plus system time and RSS
is the peak for the **whole test process** including both peers, TURN and
setup. All 15 runs finished with zero mKCP streams and TURN allocations.

```sh
cd experiments/xray-finalmask
out=$(mktemp -d)
go test -c -o "$out/lab.test" .
for trial in 1 2 3 4 5; do
    for n in 1 10 50; do
        FINALMASK_CLIENTS=$n /usr/bin/time -l "$out/lab.test" -test.v -test.run '^TestMKCPMultiClient$'
    done
done
```

The timing command above uses macOS flags. Separate race-detector checks
on `69e74ad` restarted the shared relay three times in independent
50-client fixtures. All 50 original streams completed both directions
in 6.00–6.01 s per outage. During one forced restart, Pion logged a write
to a closed UDP socket. The subsequent payload and cleanup checks passed.
A separate single-stream test survived five consecutive restarts.
See the [lab commands](README.md#reproduce).

## Measurement boundary

The 30-trial run and the scale table used lab revision `3971b75`.
The follow-up constructor validation in `69e74ad` changed setup only.
The transfer and recovery code and the measurement workload are identical.
The comparison was smoke-tested separately with that constructor.

2026-12-21, macOS arm64, Go 1.27.2, IPv4 loopback, Pion TURN v5.1.4.
Performance runs disabled race instrumentation. The machine was shared
with background tests. No traffic shaping, packet loss injection, public
TURN servers, NAT traversal or independent hosts were involved.
The experiment does not cover exit restarts, prolonged disconnects,
graceful mKCP shutdown or production resource sizing.

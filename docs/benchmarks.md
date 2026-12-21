# Local measurements

One 1200-byte request and verified response per operation, one worker, local
Pion TURN over UDP, DTLS-SRTP, certificate pinning and a paired mux echo
server. Both endpoints and the relay are in the same process. Timings
exclude setup. The byte counts cover the full process during each operation.

Apple M4, macOS arm64, Go 1.27.2. Median of five 500 ms runs on 2026-12-21.
The percentiles are medians of the five per-run percentiles. Older trees used
the same harness with their address types and a `testing.TB` fixture.

| Revision | Mean µs/op | p50 µs | p95 µs | p99 µs | Allocated B/op | Allocations/op |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| v0.7.0-beta | 97.38 | 96.71 | 108.5 | 162.3 | 21,613 | 57 |
| 831fd5a, updated 0.x | 95.35 | 94.21 | 105.4 | 146.9 | 21,603 | 57 |
| e51fbde, updated libraries | 94.18 | 92.92 | 104.0 | 136.0 | 21,664 | 63 |
| 6897849, reusable buffers | 96.87 | 96.04 | 105.7 | 129.5 | 13,981 | 57 |

```text
Allocated bytes per round trip     0         10k       20k
v0.7.0-beta                        █████████████████████▌  21,613
v1 development                     ██████████████          13,981
```

The reduction is about 35% in allocated bytes per operation. The SRTP
connection retains three 2048-byte buffers for its lifetime. This trades
fixed memory per connection for fewer temporary buffers. The timings do not
establish a throughput improvement, a reduction in peak RSS or a WAN result.

```sh
go test -run '^$' -bench Loopback -benchtime=500ms -count=5 .
make bench
make soak SOAK=2m
make soak SOAK=24h
```

[`TestSoak`](../benchmark_test.go) checks sequence numbers and bytes in a
steady loopback exchange without calling `Handover`. It logs heap size and
goroutine counts. A short run is a smoke test. Review the full 24-hour series
and reproduce sustained changes above 5%.

The v1.0.0 run predates the handover fix. As of 2026-12-21 23:20 MSK, a
separate 24-hour run on v1.0.1 (`27ab590`) was in progress with results
pending. Still needed are independent relay baselines, loss and jitter
runs and measurements of CPU, RSS and recovery time on representative hosts.

## Repeating the loss and recovery experiment

Run `make impairment` with Go, a C compiler and Docker. The test drives one
outstanding 1200-byte request at a time. After warmup, a client socket wrapper
delays large outbound writes by 1–5 ms and suppresses every twentieth one.
Small control packets and replies are unaffected. Percentiles use only
received replies. The test fails on additional loss, an unexpected reply
to a dropped packet or any payload mismatch.

On 2026-12-21 the following local run used the same test for Pion and coturn.
The Pion run used the race detector on macOS arm64. The coturn fixture ran
in a Linux container with only loopback networking, without the race detector.
The results describe each fixture separately.

| Relay | Replies | p50 | p95 | p99 | First reply after handover |
| --- | ---: | ---: | ---: | ---: | ---: |
| Pion TURN | 95/100 | 4.00 ms | 6.32 ms | 6.47 ms | 1.80 s, attempt 2 |
| coturn 4.6 | 95/100 | 4.56 ms | 6.52 ms | 6.99 ms | 2.49 s, attempt 2 |

The loss and delay injection stops before the host calls `Handover`.
Recovery includes worker restart, reconnection and waiting for the first
verified reply. A previous allocation can still consume replies until the
server expires it. The default authenticated idle timeout is 90 seconds.
The first good reply does not establish sustained recovery. These are
controlled local trials with two server implementations. Independent hosts,
bidirectional impairment and longer measurements remain open.

## Short host memory check

The separate [Go host](../test/compat/testdata/host_test.go) checks two
successive pinned sessions on different local TURN endpoints, closes their
allocations and fills a stalled single-worker queue. Each queue entry in
this test carries 1400 bytes. The 256 queued payloads alone represent
358,400 bytes before slice, pool and protocol overhead.

On 2026-12-21 at `1154bb3`, Go 1.27.2 on macOS arm64, a test binary built
without the race detector gave these process-wide high-water marks.
Each cell covers three fresh processes. Use the maximum resident set size
from macOS `/usr/bin/time -l` in bytes, divided by 1,048,576.

| Repetitions per process | Median peak RSS | Range |
| ---: | ---: | ---: |
| 1 | 15.17 MiB | 15.12–15.52 MiB |
| 50 | 19.16 MiB | 18.73–19.70 MiB |

To reproduce from the repository root with Go and a populated module cache
or network access, use an empty temporary module.

```sh
(
  set -eu
  export GOWORK=off
  root=$PWD
  tmp=$(mktemp -d)
  trap 'rm -rf -- "$tmp"' EXIT
  cp test/compat/testdata/host_test.go "$tmp/"
  cd "$tmp"
  go mod init example.org/host
  mod=github.com/romanrublev/turnrelay
  go mod edit -require="$mod@v1.0.1" -replace="$mod=$root"
  go mod tidy
  go test -mod=readonly -c -o host.test .
  for n in 1 50; do
    for i in 1 2 3; do
      /usr/bin/time -l ./host.test -test.count="$n" -test.timeout=90s
    done
  done
)
```

The measurements include Go, both relay fixtures, the paired node and the
test harness. Repetitions are sequential. These figures cannot predict
per-flow cost, concurrent host capacity, long-term retention or a deployed
engine's peak memory. Measure the complete host under its own flow limit.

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
| 185b2cd, updated 0.x | 95.35 | 94.21 | 105.4 | 146.9 | 21,603 | 57 |
| 1a7ffa6, updated libraries | 94.18 | 92.92 | 104.0 | 136.0 | 21,664 | 63 |
| dde16a4, reusable buffers | 96.87 | 96.04 | 105.7 | 129.5 | 13,981 | 57 |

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

The soak test checks sequence numbers and bytes and logs heap size and
goroutine counts. A short run is a smoke test. Review the full 24-hour series
and reproduce sustained changes above 5% before release. Still needed are
independent relay baselines, loss and jitter runs and measurements of CPU,
RSS and recovery time on representative hosts.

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
bidirectional impairment and longer measurements remain release checks.

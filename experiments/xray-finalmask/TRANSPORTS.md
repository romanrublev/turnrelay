# Changing the TURN transport under one Xray mKCP stream

The [runner](transports.sh) builds a temporary module with Xray-core
v26.12.22 (`cb0b20ee851d`) and the local TurnRelay checkout. It leaves
the lab's `go.mod` and `go.sum` intact. Core v1.1.0 introduced the
[transport options](../../docs/api-v1.md#turn-transport-and-failover).
Stock Xray has no JSON registration for this experiment.

```text
mKCP → UDP FinalMask → TurnRelay → TURN server → paired exit → mKCP
                              UDP, TCP or TLS      UDP
```

A worker can replace a TURN allocation while the authenticated mux session
keeps its identity. The exit and its session mapping must stay alive. mKCP
retransmits across the gap. A raw datagram application can lose packets.
TLS authenticates the relay. The separate pinned DTLS certificate
authenticates the exit.

## Reproduce

Run from the repository root with Go 1.27 and Python 3. Use a C compiler
for the race detector. Set `GOPROXY=off` if dependencies are already cached.

```sh
TRIALS=3 make xray-transports > transports.jsonl
python3 -B experiments/xray-finalmask/summarize_transports.py 3 < transports.jsonl
TRIALS=1 RACE=1 make xray-transports
```

The first three paths restart a local Pion TURN server on the same address.
The last two rows follow one stream through two outages on separate relays.
Only that mixed test opts into `AllowInsecureFallback`, because the route
list could cycle from TLS back to UDP. Production clients requiring relay
TLS should configure TLS on every route.

Each test uses [ClientWithRecovery](mask.go) with a cooperating exit.
It can request handover after four seconds without end-to-end replies.
A TCP stream error can trigger earlier recovery. The test sends application
traffic through the outage without calling `Handover` from the test driver.

## Loopback compatibility

With Xray-core v26.12.22 on macOS arm64 (Go 1.27.2), three trials of each
transition preserved the original mKCP stream through all 15 outages.
The runner verified 32 KiB in each direction after each outage. This
check used local relays without the race detector.

## Loopback measurements

The original measurements used Xray-core `900fb489636b` and harness `ae4889b` on
macOS arm64 with Go 1.27.2. All 15 restarts preserved the open mKCP stream.
A same-transport restart uses one route and its normal reconnect
backoff. In the mixed run the worker can try the next route sooner. This
difference in policy affects recovery time.

| Before → after | RTT p50 / p95 (ms) | Median Mbit/s | Median recovery (ms) |
| --- | ---: | ---: | ---: |
| UDP → UDP | 99.95 / 100.86 | 20.97 | 4700.0 |
| TCP → TCP | 99.97 / 100.82 | 20.99 | 2099.9 |
| TLS → TLS | 99.98 / 100.87 | 21.00 | 2750.8 |
| UDP → TCP | 100.00 / 100.90 | 20.99 | 4650.3 |
| TCP → TLS | 100.03 / 100.65 | 21.02 | 1299.6 |

Each row aggregates three trials without the race detector. RTT uses 16
verified 64-byte round trips per trial after four warmups. Percentiles use
nearest rank across 48 samples per row. Throughput counts application bytes
for 256 KiB in each direction sequentially. Both measurements precede the
outage. Recovery starts with TURN restart and includes verification of
32 KiB in each direction on the original mKCP stream.

The local scheduler, mKCP timers and random reconnect delays affect these
numbers. Three trials are a functional comparison. They cannot establish
a speed ranking, tail latency under loss or WAN behavior. The earlier
[WAN trial](WAN.md) used UDP only.

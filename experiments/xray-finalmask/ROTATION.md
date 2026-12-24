# TURN renewal under loss and on a WAN

On 24 December 2026 the embedded Xray-core v26.12.22 mKCP client
kept its original stream across a failed renewal. A local HTTPS issuer
granted a six-second lease, returned HTTP 429 on renewal and supplied
a 60-second lease through an independent backup source. Both trials
used UDP to Pion TURN v5.1.4 and a pinned SRTP exit. The servers kept
the old account valid. Expiry was enforced by the client.

We measured from the first lease's expiry to the end of an echo **started
after the backup worker became active**. The measurement includes polling,
connection setup and any retransmissions. It cannot tell how long every
application would stall. Each trial required one worker restart and one
accepted mKCP stream. A successful echo alone cannot pass the cleanup check.

## Two isolated Linux arm64 containers

The [runner](nodes.py) uses a local Docker Engine, a cached
`debian:bookworm-slim` image and an internal bridge with no published ports.
The [client](testdata/providers/provider_nodes_test.go) and issuer share
one container. The second runs two TURN endpoints on separate ports and
the exit. Each TURN socket applies a fixed delay in each direction and drops
every Nth packet independently per direction. The link starts after warmup
and stops before final shutdown. The primary allocation retires under loss.

Run from this directory with Go 1.27. The rotation runner builds a temporary
module against the checkout. The default experiment module stays unchanged.

```sh
for mode in path single; do
  python3 nodes.py --fault rotation --mode "$mode" --trials 3 --delay-ms 30 --drop-every 50
  python3 nodes.py --fault rotation --mode "$mode" --trials 3 --delay-ms 80 --drop-every 20
done
```

| Client | Server | Delay each way | Drop every | Recovery samples (ms) | Median (ms) | Dropped / counted | Clean trials |
| --- | --- | ---: | ---: | --- | ---: | ---: | ---: |
| Before | path | 30 ms | 50 | 1247, 1293, 1133 | 1247 | 20 / 1265 | 3/3 |
| Updated | path | 30 ms | 50 | 668, 747, 940 | 747 | 18 / 1245 | 3/3 |
| Updated | single | 30 ms | 50 | 745, 649, 752 | 745 | 20 / 1293 | 3/3 |
| Before | path | 80 ms | 20 | 3436, 2178, 2117 | 2178 | 48 / 1058 | 2/3 |
| Updated | path | 80 ms | 20 | 2929, 1761, 1553 | 1761 | 39 / 891 | 3/3 |
| Updated | single | 80 ms | 20 | 1803, 1600, 1710 | 1710 | 42 / 951 | 3/3 |

The baseline predates the UDP close retry and client delay changes
(Core at `1300f75` with the rotation runner). In the third 80 ms baseline
trial one allocation still existed four seconds after closing the client.
The server failed the run. The table keeps that trial's successful stream
measurement. A [separate regression test](../../relay/release_test.go)
drops the first deallocation request deliberately.

Both commands above use the updated client. It gives Pion time to retry
a lost close within the existing 250 ms budget and skips the randomized
delay when one active worker reaches expiry with another route available.
`path` retains normal multi-path behavior. `single` enables
[`SinglePath`](../../docs/api-v1.md#single-worker-listeners) on the exit.
All 12 updated trials ended with zero allocations. With three observations
per cell, the two updated medians are too close to attribute a speedup to
the server option. Use it only on a listener dedicated to one worker per client.

The client sends a 256-byte echo, waits 40 ms after completion and repeats.
A final 4096-byte echo verifies the stream. JSONL `accepts` is cumulative
across trials. `fault_elapsed_ms` is the longest timed rotation echo.
Check both process exit codes via the runner's exit status.

## One WAN account change

The [WAN fixture](testdata/providers/wan_test.go) switched **accounts on
one UDP endpoint**. The macOS arm64 client used the race detector and its
existing VPN route to a Linux amd64 host. Only the client-to-TURN leg
crossed the WAN. The HTTPS issuer ran locally. No extra impairment was
introduced. The server independently counted allocations by username.

| Observation | Result |
| --- | --- |
| First five 128-byte mKCP echo RTTs (ms) | 44.72, 98.70, 41.52, 49.94, 48.66 |
| Expiry to verified backup echo | 736.53 ms |
| Slowest 128-byte rotation echo | 307.00 ms |
| Worker restarts / streams accepted | 1 / 1 |
| Checked payload | 3136 bytes |
| Allocations created / deleted / remaining | 2 / 2 / 0 |

The client waited 200 ms between small echoes and verified a final
256-byte echo. The temporary unprivileged process exited, its files were
removed and the UDP port was free. One trial cannot establish reliability
or throughput. This did not test changing WAN endpoints, a third-party
issuer, a service login or the [earlier TURN restart scenario](WAN.md).
See [how to rehearse account changes](WAN.md#account-rotation).

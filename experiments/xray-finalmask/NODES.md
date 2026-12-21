# Does the paired path still work when the TURN socket is busy?

The end-to-end detector asks the exit to echo a fresh probe. The previous
detector watched for *any* incoming packet from TURN. This distinction
matters when a relay stays reachable but loses the client's allocation.

## Two isolated nodes

On 21 December 2026 UTC, two Linux/arm64 containers ran on a private
Docker Desktop bridge on one macOS host. Each container had its own IP
and network namespace. The runner used Go 1.27.2, TurnRelay v1.0.1,
Pion TURN v5.1.4 and Xray-core `900fb489636b`. Tests used the default
mKCP configuration with one worker per client. No public relays, published
ports, host traffic shaping or changes to Xray were involved.

```text
Node A                                      Node B
mKCP client                                 Pion TURN :3478
    ↓ ↑                                         ↓ ↑
client mask + TurnRelay ← shaped UDP link → TURN allocation
                                                ↓ ↑
                                            SRTP exit :4444
                                                ↓ ↑
                                            mux → server mask → mKCP echo
```

[The client and exit](nodes_test.go) control their own sockets.
[TURN](node_relay_test.go) and the exit run in separate processes on B.
The only path between the client and the exit is through TURN. The exit
checks the relay's source IP. The client pins the generated certificate.
A temporary shared directory carries the public pin, synchronization flags,
accept count and results. Payloads travel over the network.

## Results

| Fault | Delay each way (ms) | Drop every N | Policy | Echoes | Median / max (s) | Restarts | Remaining |
| --- | ---: | ---: | --- | ---: | ---: | ---: | ---: |
| restart | 30 | 50 | path | 10/10 | 5.10 / 6.05 | 10 | 0 |
| restart | 30 | 50 | legacy | 10/10 | 5.15 / 13.95 | 11 | 1 |
| restart | 80 | 20 | path | 10/10 | 5.75 / 6.85 | 10 | 0 |
| restart | 80 | 20 | legacy | 10/10 | 6.90 / 13.90 | 13 | 3 |
| keepalive | 30 | 50 | path | 5/5 | 5.10 / 13.75 | 6 | 0 |
| keepalive | 30 | 50 | legacy | 0/5 | — | 0 | 0 |
| pause | 30 | 50 | path | 5/5 | 1.95 / 2.35 | 0 | 0 |
| pause | 30 | 50 | legacy | 5/5 | 1.60 / 1.95 | 0 | 0 |

Each row shows verified marker replies within 18 s, median and slowest
successful marker times, total worker restarts and the sum of TURN
allocations still present four seconds after closing clients. An echo
can succeed even when cleanup fails. The next table shows the measured number of
periodic drops divided by datagrams observed by the shaper, across both
directions. The independent counters start over each trial. Packets
dropped during a pause or abandoned when the socket closes are excluded
from the periodic drop count. These are small, deterministic trials,
not estimates of field reliability.

| Fault | Delay each way (ms) | Drop every N | Policy | Periodic drops / packets | Pause drops | RTT median (ms) | Echo Mbit/s |
| --- | ---: | ---: | --- | ---: | ---: | ---: | ---: |
| restart | 30 | 50 | path | 66/3937 | 0 | 105.8 | 1.76 |
| restart | 30 | 50 | legacy | 104/5791 | 0 | 102.8 | 2.09 |
| restart | 80 | 20 | path | 334/6871 | 0 | 204.5 | 1.16 |
| restart | 80 | 20 | legacy | 428/8738 | 0 | 201.0 | 1.10 |
| keepalive | 30 | 50 | path | 41/2316 | 0 | 102.1 | 1.49 |
| keepalive | 30 | 50 | legacy | 42/2306 | 0 | 101.1 | 1.50 |
| pause | 30 | 50 | path | 27/1959 | 484 | 105.1 | 1.76 |
| pause | 30 | 50 | legacy | 24/1944 | 589 | 101.2 | 2.10 |

RTT is the median across all five pre-fault 64-byte samples per trial,
pooled by group. Echo Mbit/s is the median pre-fault payload rate.
`path` uses `ClientWithRecovery`. `legacy` uses `Client` with
`DialWithRecovery`. All successful trials retained the original stream.

- **Restart.** Both modes returned an echo in 20/20 trials. Across those
  trials, median recovery took 5.40 s with path probes and 6.27 s with
  socket silence. Both legacy groups failed their cleanup check. In four
  trials the worker restarted twice, the relay held two allocations after
  recovery and one remained after close. The fixture then destroyed the
  relay. We did not measure how long these allocations would otherwise
  have lasted. The path groups had zero outstanding allocations.
- **Keepalive.** This synthetic control produced the clearest difference.
  The legacy client received 34–35 STUN indications in each trial and
  never replaced its lost path within 18 s. The path detector received
  7–8 indications before moving off the old socket. It recovered in
  5/5 trials. One required two worker restarts and 13.75 s.
- **Pause.** Both modes rode out all five short blackouts without a
  worker restart. The path detector did not improve median response
  time here. These figures do not predict performance on other links.

The first restart groups ran during development. The subsequent
multi-worker timer fix does not change this single-worker policy.
Later changes added shutdown checks, a keepalive control and observation
of actual indications. The pause and keepalive groups ran on `72a9aa6`.
The [previous comparison](RESULTS.md) with Xray PR #7532 used a different
fixture. The present results compare only two TurnRelay policies.

## What the timer includes

1. Start a fresh authenticated dialer, open a single mKCP stream, check a
   64-byte echo and enable [the link scheduler](node_link_test.go). It
   delays each direction independently with FIFO queues and absolute
   delivery times. The schedule covers relay control, payloads and
   reconnects. Initial setup and final deallocation are unshaped.
2. Check five 64-byte round trips and a 64 KiB echo. Start the timer
   immediately before asking the relay to restart or pause. Restart
   closes and rebinds TURN on B, leaving the exit and its session mapping
   alive. A pause drops both directions for 1.5 s without closing TURN.
   The keepalive control restarts TURN and sends a STUN Binding indication
   every 500 ms to the original client socket for up to 20 s.
3. Time a new 64-byte echo on the original endpoints. This includes file
   synchronization, reconnect and retransmission. Verify a further 64 KiB
   echo after success. Each complete trial compares 131,520 returned
   bytes with their originals. One mKCP accept per trial is required.
   No application redial or explicit host handover is allowed.
4. Sample live allocations, disable shaping, close the client and inspect
   the relay again before destroying it. The exit sets the allocation
   idle timeout to five seconds. The client may recover before a previous
   allocation has expired. The run fails if a relay still owns an allocation
   after the cleanup window.

The client records a legacy keepalive marker timeout as a measured
`timeout`, with no recovery latency sample. Other errors fail the run.
Pre- and post-fault `mbps` fields measure a single 64 KiB payload divided
by full echo time. They are not comparable to the sequential bidirectional
throughput metric in [the earlier loopback comparison](RESULTS.md).

## Reproduce

Use Python 3, Go 1.27 and a local Docker Engine on a Unix socket.
Cache `debian:bookworm-slim` and the Go dependencies first. The runner
uses that image's local ID and never pulls it. Run from the repository root.
`make xray-nodes` runs one path-mode restart at 30 ms per direction with
every 50th packet dropped. The full run saves each group's output in
`.jsonl`, diagnostics in `.log` and exit code in `.status`. A nonzero
exit code prints a warning and the remaining groups still run.

```sh
run_trial_group() (
    xray_group="$1-$2-$3-$4-$5"
    xray_status=0
    python3 experiments/xray-finalmask/nodes.py --mode "$1" --fault "$2" \
        --delay-ms "$3" --drop-every "$4" --trials "$5" --verbose \
        > "$xray_group.jsonl" 2> "$xray_group.log" || xray_status=$?
    printf '%s\n' "$xray_status" > "$xray_group.status"
    if [ "$xray_status" -ne 0 ]; then
        printf 'Runner exited with %s. Inspect %s.log for failed checks.\n' \
            "$xray_status" "$xray_group" >&2
    fi
)
for xray_mode in path legacy; do
    run_trial_group "$xray_mode" restart 30 50 10
    run_trial_group "$xray_mode" restart 80 20 10
    run_trial_group "$xray_mode" keepalive 30 50 5
    run_trial_group "$xray_mode" pause 30 50 5
done
```

Each JSON line combines client and relay observations for a numbered
trial. Use the same ID only within one group. For the client policies,
probe format, timers and constraints, see [recovery](README.md#recovery-and-failure-boundaries).
The experiment does not cover a WAN, independent physical hosts, NAT
changes, exit loss, random bursts or long outages.

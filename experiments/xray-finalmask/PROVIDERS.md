# Dynamic TURN sources under Xray FinalMask and mKCP

From the repository root, run the [standalone example](../../examples/xray-dynamic/)
or the race-enabled integration tests.

```sh
make xray-dynamic
TRIALS=3 make xray-mkcp-providers
```

The [test runner](providers.sh) copies the lab to a temporary directory
and selects Core from the checkout. The default lab keeps its released
Core dependency. The tests use Go 1.27, a C compiler and Xray-core
v26.12.22 (`cb0b20ee851d`). All sockets are local. When the module cache
is populated, use `GOPROXY=off` to disable downloads.

The suite also rehearses [account rotation](ROTATION.md) with a loopback
subprocess. The isolated Docker and WAN runs require separate commands.

## What changes during a stream

[One client](testdata/providers/rotation_test.go) uses a named primary
and backup with independent allowlists. A local HTTPS service issues two
four-second leases. On the third primary request it returns HTTP 429.
The client continues using the current allocation until expiry, then
switches to the backup. Both transitions happen automatically. Each
scenario uses a single transport throughout.

- UDP and TCP renew on a different TURN address. TLS renews on the
  original address, then switches to a backup with a different trust root.
  All three scenarios keep the same paired server, mux password and
  certificate pin. The TURN-to-peer leg uses UDP.
- The lab uses the standard TURN fixture accounts. The standalone example
  separately checks distinct usernames and passwords for each listener.
- The test continuously exchanges random 4 KiB payloads in both directions
  with a 40 ms pause between rounds. It checks every byte, the original
  mKCP endpoints, the logical peer, the number of accepted streams and the
  active TURN allocations. It finishes with 32 KiB each way. After closing,
  the test checks that active streams and allocations reach zero.

[Two clients](testdata/providers/multiclient_test.go) share a credential
manager. Each has a separate dialer, mux session and mKCP stream. A single
429 pauses the primary for both. The test checks two backup allocations
and distinct tagged 8 KiB payloads per client and direction.

## Local measurements

Three macOS arm64 runs on Go 1.27.2 and one isolated Linux arm64 run on
Go 1.27.5 used the race detector. Each number is the longest timed 4 KiB
bidirectional exchange observed in that run, in milliseconds. It includes
application transfer and any retransmissions. It does not measure individual
packet loss or the exact duration of a network outage.

| Client to TURN | macOS 1 | macOS 2 | macOS 3 | Linux |
| --- | ---: | ---: | ---: | ---: |
| UDP | 860 | 858 | 709 | 511 |
| TCP | 899 | 508 | 859 | 758 |
| TLS | 759 | 759 | 859 | 1049 |

All 12 single-client runs preserved one stream through both transitions.
The two-client case passed in all four runs with 22 verified rounds per
run. The local Pion server sometimes logged a broken pipe while sending
TLS `close_notify` on a retiring socket. The tests still verified fresh
replies on the replacement path and zero allocations at shutdown.

These runs cover loopback under test conditions. Packet loss, latency,
expiry enforcement and service limits on a real WAN can differ. The
[previous WAN experiment](WAN.md) tested a relay restart with a different
configuration.

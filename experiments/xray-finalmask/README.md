# Xray UDP FinalMask and mKCP on loopback

Can a single Xray mKCP stream survive replacement of its TURN allocation?
This test-only Go 1.27 module pairs TurnRelay Core v1.0.1 with Xray-core
`900fb489636b`. It uses the snapshot's Go APIs directly. There is no Xray
JSON registration, released mask or dependency on the stable outbound adapter.

From the repository root, run

```sh
cd experiments/xray-finalmask
GOWORK=off go test -v -count=1 ./...
GOWORK=off go test -race -count=1 ./...
```

The tests bind ephemeral UDP sockets on 127.0.0.1. Once Go dependencies
are cached they can run with `GOPROXY=off`. Each fixture has a 15-second
deadline, local TURN credentials, a freshly generated and pinned DTLS
certificate, and a shared test password for mux authentication.

## What the tests exercise

`TestMKCPHandover` connects Xray's `kcp.DialKCP` and `kcp.NewListener`
through `internet.FinalMask`. The client sends packets through a real Pion
TURN server to an SRTP listener feeding `mux.Server`. After comparing
32 KiB of random bytes in each direction, the test restarts TURN on the
same port and signals `Dialer.Handover`. It immediately submits another
32 KiB each way on the original endpoints. It checks the TURN allocation
count (1 → 0 → 1), a worker restart, the same authenticated session
identity and a single accepted mKCP stream.

`TestFinalMaskDatagrams` runs the packet layer directly. It round-trips
all three mux control prefixes as data and tests both size limits.
`TestSessionIsolation` feeds the bridge a fixed sequence of session IDs
and checks that it skips a foreign packet and delivers the next paired one.

## Scope of the bridge

- The mask owns the UDP path via `HandleDial` and `HandleListen`. Xray's
  client wrapper supplies `0.0.0.0:0` on writes. The bridge validates the
  dial destination and forwards only to the configured SRTP endpoint.
- The mKCP listener expects a UDP address. The bridge binds the first
  authenticated `mux.SessionAddr` to a synthetic `127.0.0.1:1` used only as
  metadata. It discards packets from other IDs without interrupting the
  listener. This fixture supports one paired client.
- A zero byte precedes every payload to keep it clear of reserved mux
  prefixes. Both ends require this framing. The payload budget is 1–1399
  bytes (`turnrelay.MaxPayload - 1`), including mKCP headers. The snapshot's
  default mKCP MTU is 1350 bytes.
- The test shortens mux allocation idle expiry to two seconds to retire a
  stale SRTP path. It explicitly terminates mKCP sessions during teardown.
  Recovery depends on the explicit handover signal and the surviving mux
  server. The test makes no claim about automatic detection, graceful
  shutdown, public relays, WAN timing or other Xray versions.

# One Xray mKCP stream across three TURN accounts

This Go example starts both ends of an Xray-core v26.12.22 mKCP stream
and keeps sending data while TurnRelay changes its TURN account twice.
Run it from the repository root with Go 1.27.

```sh
make xray-dynamic
```

You can also run `GOWORK=off go run -mod=readonly .` in this directory.
The module uses relative Go replacements for the local Core and
[paired FinalMask](../../experiments/xray-finalmask/README.md). After
dependencies are cached, `GOPROXY=off` runs the example offline. All
listeners use ephemeral IPv4 loopback ports. No external account is needed.

## Expected output

Look for these three lines among the Xray diagnostics.

```text
initial allocation — verified both directions on the original stream
new account and relay — verified both directions on the original stream
backup after HTTP 429 — verified both directions on the original stream
```

[The issuer](issuer.go) starts three Pion TURN listeners. Each accepts
only its own random username and password. A local HTTPS service with
a per-run bearer token returns short leases for the first two accounts.
Its next primary request returns HTTP 429. A separate endpoint on the
same service supplies the backup account.

| Phase | Issuer path | TURN account | Issued lifetime |
| --- | --- | --- | --- |
| Start | `/primary` | First | 4 seconds |
| Scheduled renewal | `/primary` | Second | 5 seconds |
| Rate limit on renewal | `/backup` | Third | 60 seconds |

The short lifetimes exercise client renewal. The local servers keep their
accounts valid until shutdown. This example does not exercise server-side
revocation. The server accepts TURN permissions only for loopback IPs.

## Embedding the two ends

[The host](main.go) wires the two ends together in one process.

1. The server starts an SRTP listener with a temporary DTLS certificate,
   creates an authenticated mux with `finalmask.NewServer` and passes
   accepted paths to `server.Handle`. The server mask goes into Xray's
   `kcp.NewListener`. The allocation idle timeout is two seconds for this
   local test. Long network delays may require a larger value.
   This listener enables [`SinglePath`](../../docs/api-v1.md#single-worker-listeners)
   because every session uses one worker. Leave it disabled if any client
   uses more than one worker.
2. The client pins the paired certificate, uses a shared session password
   and registers two [HTTPS credential sources](../../docs/providers.md).
   Each source has its own relay allowlist. Core uses UDP to TURN here.
3. After the worker is ready, the client attaches
   `finalmask.ClientWithRecovery` to `internet.MemoryStreamConfig` and calls
   `kcp.DialKCP` once. The host checks both directions on the original
   endpoints with fresh 4 KiB payloads. Each phase requires the expected
   allocation, a single accepted stream and a complete exchange.

The host exits after the third phase or fails within its 25-second session
budget. For a deployed pair, exchange the verified certificate fingerprint
and password over a trusted channel, and use your own authorized issuers.
Stock Xray JSON cannot register this experimental Go mask.

For TCP, verified TLS, a shared provider across two clients and timing data,
see the [provider tests](../../experiments/xray-finalmask/PROVIDERS.md).

# Two embedded Xray UDP flows through local TURN

Run the example from this directory with Go 1.27.

```sh
go run .
```

The first build may download dependencies. The program itself uses only
IPv4 loopback, ephemeral UDP ports, fresh passwords and an in-memory DTLS
certificate. It needs no external TURN service, Xray executable or config
file.

[go.mod](go.mod) pins TurnRelay Core v1.2.0 and Xray-core v26.12.31
(`b1ed35bdafa1`). It uses the published [xray/v0.3.0 adapter](https://github.com/romanrublev/turnrelay/releases/tag/xray/v0.3.0).
You can copy this directory into a separate project.
For a standalone example with published dependencies on Xray-core v26.12.22,
use [the v0.2.1 example](https://github.com/romanrublev/turnrelay/tree/17cc33668d45078e9953e965a3ea357badfbd3a4/examples/xray-paired).

### What to expect

An example run, omitting Xray startup and routing logs, printed

```text
before restart: 2 allocations, 2 distinct sessions, both replies verified
restarted TURN: 0 allocations
after handover: 2 allocations, same sessions, both replies verified, recovery=2.59s
Xray closed: 0 allocations, 0 active workers
```

[host.go](host.go) registers the outbound with Xray's manager. Two
`core.Dial` calls use the dispatcher to reach the same fixed UDP peer. Each
flow has its own TurnRelay dialer, packet connection and worker. The client
pins the peer certificate. The peer authenticates each allocation with the
mux password over SRTP.

[main.go](main.go) checks the requests at the peer and queues the replies in
reverse order. It reads both flows in their original order and compares the
exact payloads. Then it restarts the [Pion TURN server](turn.go) on the same
address and calls `Handover` on both dialers. The same open Xray connections
must pass another exchange with the original per-flow mux session IDs.
Closing Xray must stop both pools and release the new TURN allocations.

Recovery time runs from the first TURN shutdown through verification of both
new replies. It includes waiting for the old peer handlers to expire before
handover, since a stale handler can consume a reply. This example shortens
the allocation idle timeout from 90 seconds to 2 seconds. It sends no
application packets during the outage. Automatic outage detection, packet
loss and WAN timing are outside this check.

The example uses a 15-second context deadline and exits with an error on
failure. It covers one paired UDP destination. See the [adapter
contract](../../xray/README.md) for limits on embedded hosts.

### Verify

```sh
go vet ./...
go test -race -count=1 ./...
```

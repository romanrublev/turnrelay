# Stable UDP peer across an mKCP route change

[peer_test.go](peer_test.go) uses the Xray-core Go API and the standard
library. It needs no Xray patches, TurnRelay checkout or network sockets.
With Go 1.27 and a C compiler, run these commands from the directory
containing the test. They create a temporary module and pin Xray-core.
If dependencies are cached, run `export GOPROXY=off` first for an offline run.

```sh
(
  set -eu
  tmp=$(mktemp -d)
  cp peer_test.go "$tmp/"
  cd "$tmp"
  export GOWORK=off
  go mod init example.org/peer
  go mod edit -require=github.com/xtls/xray-core@v1.260327.1-0.20261221023941-900fb489636b
  go test -mod=mod -race -v -count=1 .
)
```

`TestStablePeer` calls `kcp.NewListener` and `kcp.DialKCP` once. The UDP
FinalMask replaces both in-memory datagram queues between two exchanges.
The listener keeps receiving the same logical source `[2001:db8::1]:1`
from `ReadFrom`. It must send replies to that address via `WriteTo`.
The documentation addresses are metadata only. On the client, Xray uses
`0.0.0.0:0` as a placeholder when the mask handles dialing.

A pass requires distinct request and reply bytes on the original stream
before and after the switch, the expected server-side `RemoteAddr`, one
accept and one active connection. The test switches routes explicitly.
It does not exercise outage detection, TURN or WAN recovery.

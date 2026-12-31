# TurnRelay Core v1.2.1

[Русский](release-notes-v1.2.1.ru.md) · [Go API](api-v1.md) · [Compatibility](compatibility.md)

Upgrade the Go module that builds your macOS exit server, then rebuild it.

```sh
go get github.com/romanrublev/turnrelay@v1.2.1
```

The [adapters](migration.md#install-the-release) `xray/v0.3.0` and
`singbox/v1.1.0` still require Core v1.2.0. Both were tested with v1.2.1
selected directly by the host. The public Go API, configuration and wire
format are unchanged.

## UDP replies on macOS

On Darwin, a new outbound UDP association on an exit server could share
a port with another IPv4 socket. Replies could reach that socket instead.
This affects servers where `exit.ServerOptions.Bind` is empty or set to
a wildcard such as `0.0.0.0` or `::`. Apply the patch on the exit server.

The [server](../exit/server_darwin.go) now asks the OS for a port, closes
the temporary socket and explicitly binds that port before sending data.
It tries up to four candidates total, retrying only if the explicit bind
returns `EADDRINUSE`. Cancellation stops retries. A specific IP or another
OS still uses one bind. The patch adds no datagram retransmissions.

## Local checks

In a macOS loopback test with 256 associations, four replies reached
unrelated sockets before the fix. All 256 reached the intended sockets
afterward. The [regression tests](../exit/server_darwin_test.go) cover
collisions, the attempt limit and cancellation.

The [FinalMask tests](../experiments/xray-finalmask/multiclient_test.go)
now stop reads while keeping writes available during mKCP shutdown and wait
for echo handlers to finish. Only the test harness changed for mKCP.
Xray-core, the transport and the 90-second timeout for the FinalMask test package are unchanged.

These local checks do not establish the cause of the earlier CI timeout.
Local validation included a two-minute soak with 10,082 verified datagrams.
It did not cover a WAN deployment or 24 hours of continuous traffic.
